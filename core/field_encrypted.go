package core

import (
	"context"
	"crypto/sha256"
	"database/sql/driver"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"

	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/pocketbase/pocketbase/core/validators"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/spf13/cast"
)

func init() {
	Fields[FieldTypeEncrypted] = func() Field {
		return &EncryptedField{}
	}

	// Accept common alternate type names from external collection schemas.
	// The canonical serialized type remains "encrypted".
	Fields["encryptedText"] = func() Field { return &EncryptedField{} }
	Fields["secret"] = func() Field { return &EncryptedField{} }
	Fields["ciphertext"] = func() Field { return &EncryptedField{} }
}

const FieldTypeEncrypted = "encrypted"

// encryptedFieldEnvelopePrefix marks a field value produced by EncryptedField.
//
// The suffix is the standard base64 encoded AES-256-GCM nonce+ciphertext
// produced by tools/security. The prefix makes the stored envelope explicit
// and allows plaintext values written before a field conversion/migration to
// remain readable until they are saved again.
const encryptedFieldEnvelopePrefix = "pbenc1:"

const defaultEncryptedFieldMaxLength = 5000

// EncryptedFieldKeyEnv is the fallback environment variable name used when a
// field does not declare its own key environment and the app was not configured
// with EncryptionEnv.
const EncryptedFieldKeyEnv = "PB_ENCRYPTION_KEY"

var encryptedFieldEnvNameRegex = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// encryptedFieldProvider is implemented by field types that store encrypted
// envelopes and must be decrypted after a database scan.
type encryptedFieldProvider interface {
	IsEncryptedField() bool
	EncryptionKeyEnvName() string
}

var (
	_ Field                 = (*EncryptedField)(nil)
	_ AppDriverValuer       = (*EncryptedField)(nil)
	_ DriverValuer          = (*EncryptedField)(nil)
	_ MaxBodySizeCalculator = (*EncryptedField)(nil)
)

// EncryptedField defines a text-like field whose value is encrypted with
// AES-256-GCM before it is persisted.
//
// Records loaded through App.RecordQuery are decrypted automatically, so the
// normal Record API and JSON responses continue to expose the plaintext value
// to the application. Direct database reads, SQL dumps, database files and
// backups contain only the encrypted envelope.
//
// The encryption key is read from an environment variable. By default the app's
// EncryptionEnv configuration is used (the value of that environment variable
// must be a 32-character AES key). A field-specific KeyEnv and the standard
// PB_ENCRYPTION_KEY variable are accepted as fallbacks.
//
// Encrypted fields do not support filter or sort expressions because the
// random GCM nonce makes ciphertext comparisons and LIKE searches meaningless.
type EncryptedField struct {
	// Name (required) is the unique name of the field.
	Name string `form:"name" json:"name"`

	// Id is the unique stable field identifier.
	Id string `form:"id" json:"id"`

	// System prevents the renaming and removal of the field.
	System bool `form:"system" json:"system"`

	// Hidden hides the field from the API response.
	Hidden bool `form:"hidden" json:"hidden"`

	// Presentable hints the Dashboard UI to use the underlying
	// field record value in the relation preview label.
	Presentable bool `form:"presentable" json:"presentable"`

	// Help is an extra text explaining what the field is about.
	Help string `form:"help" json:"help"`

	// KeyEnv optionally names the environment variable containing the AES key.
	//
	// When empty, the app EncryptionEnv configuration is used, followed by
	// PB_ENCRYPTION_KEY. The environment variable value may be exactly 32
	// bytes for AES-256 or an arbitrary secret that is hashed with SHA-256.
	KeyEnv string `form:"keyEnv" json:"keyEnv,omitempty"`

	// Min specifies the minimum required plaintext character count.
	Min int `form:"min" json:"min"`

	// Max specifies the maximum allowed plaintext character count.
	//
	// If zero, a default limit of 5000 characters is applied.
	Max int `form:"max" json:"max"`

	// Pattern specifies an optional regex pattern to match against the plaintext.
	Pattern string `form:"pattern" json:"pattern"`

	// Required will require the field value to be non-empty string.
	Required bool `form:"required" json:"required"`

	// keyCache caches the normalized AES key for this field instance.
	// Field instances are shared by the cached collection schema and the key
	// environment is treated as static for the lifetime of a process/app.
	keyCacheMu   sync.RWMutex
	cachedCipher *security.AESGCM
}

// Type implements [Field.Type] interface method.
func (f *EncryptedField) Type() string {
	return FieldTypeEncrypted
}

// GetId implements [Field.GetId] interface method.
func (f *EncryptedField) GetId() string {
	return f.Id
}

// SetId implements [Field.SetId] interface method.
func (f *EncryptedField) SetId(id string) {
	f.Id = id
}

// GetName implements [Field.GetName] interface method.
func (f *EncryptedField) GetName() string {
	return f.Name
}

// SetName implements [Field.SetName] interface method.
func (f *EncryptedField) SetName(name string) {
	f.Name = name
}

// GetSystem implements [Field.GetSystem] interface method.
func (f *EncryptedField) GetSystem() bool {
	return f.System
}

// SetSystem implements [Field.SetSystem] interface method.
func (f *EncryptedField) SetSystem(system bool) {
	f.System = system
}

// GetHidden implements [Field.GetHidden] interface method.
func (f *EncryptedField) GetHidden() bool {
	return f.Hidden
}

// SetHidden implements [Field.SetHidden] interface method.
func (f *EncryptedField) SetHidden(hidden bool) {
	f.Hidden = hidden
}

// ColumnType implements [Field.ColumnType] interface method.
func (f *EncryptedField) ColumnType(app App) string {
	return "TEXT DEFAULT '' NOT NULL"
}

// PrepareValue implements [Field.PrepareValue] interface method.
func (f *EncryptedField) PrepareValue(record *Record, raw any) (any, error) {
	return cast.ToString(raw), nil
}

// ValidateValue implements [Field.ValidateValue] interface method.
func (f *EncryptedField) ValidateValue(ctx context.Context, app App, record *Record) error {
	value, ok := record.GetRaw(f.Name).(string)
	if !ok {
		return validators.ErrUnsupportedValueType
	}

	return f.ValidatePlainValue(value)
}

// ValidatePlainValue validates the provided plaintext string against the field settings.
func (f *EncryptedField) ValidatePlainValue(value string) error {
	if f.Required {
		if err := validation.Required.Validate(value); err != nil {
			return err
		}
	}

	if value == "" {
		return nil
	}

	length := len([]rune(value))

	if f.Min > 0 && length < f.Min {
		return validation.NewError("validation_min_text_constraint", "Must be at least {{.min}} character(s).").
			SetParams(map[string]any{"min": f.Min})
	}

	max := f.Max
	if max == 0 {
		max = defaultEncryptedFieldMaxLength
	}

	if max > 0 && length > max {
		return validation.NewError("validation_max_text_constraint", "Must be no more than {{.max}} character(s).").
			SetParams(map[string]any{"max": max})
	}

	if f.Pattern != "" {
		match, _ := regexp.MatchString(f.Pattern, value)
		if !match {
			return validation.NewError("validation_invalid_format", "Invalid value format.")
		}
	}

	return nil
}

// ValidateSettings implements [Field.ValidateSettings] interface method.
func (f *EncryptedField) ValidateSettings(ctx context.Context, app App, collection *Collection) error {
	return validation.ValidateStruct(f,
		validation.Field(&f.Id, validation.By(DefaultFieldIdValidationRule)),
		validation.Field(&f.Name, validation.By(DefaultFieldNameValidationRule)),
		validation.Field(&f.Help, validation.By(DefaultFieldHelpValidationRule)),
		validation.Field(&f.KeyEnv, validation.When(f.KeyEnv != "", validation.By(func(value any) error {
			name, _ := value.(string)
			if !encryptedFieldEnvNameRegex.MatchString(name) {
				return validation.NewError("validation_invalid_env_name", "Invalid environment variable name.")
			}
			return nil
		}))),
		validation.Field(&f.Min, validation.Min(0), validation.Max(maxSafeJSONInt)),
		validation.Field(&f.Max, validation.Min(f.Min), validation.Max(maxSafeJSONInt)),
		validation.Field(&f.Pattern, validation.By(validators.IsRegex)),
	)
}

// CalculateMaxBodySize implements [MaxBodySizeCalculator].
func (f *EncryptedField) CalculateMaxBodySize() int64 {
	if f.Max > 0 {
		return int64(f.Max)
	}
	return defaultEncryptedFieldMaxLength
}

// IsEncryptedField marks the field as non-searchable and enables record decryption.
func (f *EncryptedField) IsEncryptedField() bool {
	return true
}

// EncryptionKeyEnvName returns the optional field-specific key environment name.
func (f *EncryptedField) EncryptionKeyEnvName() string {
	return f.KeyEnv
}

// DriverValue implements the legacy [DriverValuer] interface.
//
// Application saves use DriverValueForApp so that the app-configured key
// environment can be resolved. This method is useful for direct field tests
// and resolves the field-specific or standard fallback environment.
func (f *EncryptedField) DriverValue(record *Record) (driver.Value, error) {
	return f.DriverValueForApp(nil, record)
}

// DriverValueForApp implements [AppDriverValuer] and encrypts the current
// plaintext record value for database persistence.
func (f *EncryptedField) DriverValueForApp(app App, record *Record) (driver.Value, error) {
	plain := cast.ToString(record.GetRaw(f.Name))
	return encryptEncryptedFieldValue(f, app, plain)
}

func encryptedFieldKeyBytes(fieldName string, keyEnv string, app App) ([]byte, error) {
	envNames := make([]string, 0, 3)

	addEnvName := func(name string) {
		if name != "" && !slices.Contains(envNames, name) {
			envNames = append(envNames, name)
		}
	}

	addEnvName(keyEnv)
	if app != nil {
		addEnvName(app.EncryptionEnv())
	}
	addEnvName(EncryptedFieldKeyEnv)

	for _, envName := range envNames {
		secret := os.Getenv(envName)
		if secret == "" {
			continue
		}

		// Preserve the existing PocketBase convention of a raw 32-byte AES key.
		// Hash arbitrary passphrases so deployment keys do not have to be exactly
		// 32 characters while still using AES-256.
		if len(secret) == 32 {
			return []byte(secret), nil
		}

		sum := sha256.Sum256([]byte(secret))
		return sum[:], nil
	}

	return nil, fmt.Errorf(
		"encrypted field %q requires an encryption key in one of the environment variables %s",
		fieldName,
		strings.Join(envNames, ", "),
	)
}

func encryptEncryptedFieldValue(f *EncryptedField, app App, plain string) (string, error) {
	if plain == "" {
		return "", nil
	}

	gcm, err := f.resolveEncryptedCipher(app)
	if err != nil {
		return "", err
	}

	sealed, err := gcm.Encrypt([]byte(plain))
	if err != nil {
		return "", fmt.Errorf("failed to encrypt encrypted field %q: %w", f.Name, err)
	}

	return encryptedFieldEnvelopePrefix + sealed, nil
}

func decryptEncryptedFieldValue(f *EncryptedField, app App, stored string) (string, error) {
	if stored == "" {
		return "", nil
	}

	// Values without the envelope prefix are treated as legacy plaintext.
	if !strings.HasPrefix(stored, encryptedFieldEnvelopePrefix) {
		return stored, nil
	}

	gcm, err := f.resolveEncryptedCipher(app)
	if err != nil {
		return "", err
	}

	sealed := strings.TrimPrefix(stored, encryptedFieldEnvelopePrefix)
	plain, err := gcm.Decrypt(sealed)
	if err != nil {
		return "", fmt.Errorf("failed to decrypt encrypted field %q: %w", f.Name, err)
	}

	return string(plain), nil
}

func (f *EncryptedField) resolveEncryptedCipher(app App) (*security.AESGCM, error) {
	f.keyCacheMu.RLock()
	cachedCipher := f.cachedCipher
	f.keyCacheMu.RUnlock()

	if cachedCipher != nil {
		return cachedCipher, nil
	}

	key, err := encryptedFieldKeyBytes(f.Name, f.KeyEnv, app)
	if err != nil {
		return nil, err
	}

	cipher, err := security.NewAESGCM(key)
	if err != nil {
		return nil, fmt.Errorf("invalid encryption key for encrypted field %q: %w", f.Name, err)
	}

	f.keyCacheMu.Lock()
	f.cachedCipher = cipher
	f.keyCacheMu.Unlock()

	return cipher, nil
}

func decryptRecordEncryptedFields(app App, record *Record) error {
	if record == nil || record.Collection() == nil {
		return nil
	}

	for _, field := range record.Collection().Fields {
		encryptedField, ok := field.(*EncryptedField)
		if !ok {
			continue
		}

		stored, ok := record.GetRaw(encryptedField.Name).(string)
		if !ok {
			continue
		}

		plain, err := decryptEncryptedFieldValue(encryptedField, app, stored)
		if err != nil {
			return err
		}

		// Loaded records keep their scanned database values in originalData.
		// Replace the ciphertext there so Record.Get, PublicExport and clones
		// all observe the decrypted application value.
		record.originalData[encryptedField.Name] = plain
	}

	return nil
}

func decryptRecordsEncryptedFields(app App, records []*Record) error {
	for _, record := range records {
		if err := decryptRecordEncryptedFields(app, record); err != nil {
			return err
		}
	}
	return nil
}
