package core

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/spf13/cast"
)

const (
	recordCallbackHookId = "__pbRecordCallbackDispatcher__"

	defaultCallbackMaxRetries    = 3
	defaultCallbackHTTPTimeout   = 10 * time.Second
	defaultCallbackResponseLimit = 1 << 20
)

// defaultCallbackBackoff contains the delays before retries 1, 2 and 3.
// The intervals increase so a temporarily unavailable endpoint is not
// hammered while still recovering quickly for local/test callbacks.
var defaultCallbackBackoff = []time.Duration{
	100 * time.Millisecond,
	300 * time.Millisecond,
	900 * time.Millisecond,
}

// CallbackPayload is the JSON body posted to a collection callback URL.
//
// Before and After are the canonical full field snapshots. The additional
// old/new and record aliases keep the payload convenient for integrations
// that use other common webhook field names.
type CallbackPayload struct {
	DeliveryID string `json:"deliveryId"`
	Event      string `json:"event"`
	Action     string `json:"action"`
	Type       string `json:"type"`

	CollectionID   string `json:"collectionId"`
	CollectionName string `json:"collectionName"`
	Collection     string `json:"collection"`

	RecordID string `json:"recordId"`
	ID       string `json:"id"`

	Before  map[string]any `json:"before"`
	After   map[string]any `json:"after"`
	Changed map[string]any `json:"changed,omitempty"`

	Timestamp time.Time `json:"timestamp"`

	Old       map[string]any `json:"old,omitempty"`
	New       map[string]any `json:"new,omitempty"`
	Previous  map[string]any `json:"previous,omitempty"`
	Current   map[string]any `json:"current,omitempty"`
	OldRecord map[string]any `json:"oldRecord,omitempty"`
	NewRecord map[string]any `json:"newRecord,omitempty"`
	OldData   map[string]any `json:"oldData,omitempty"`
	NewData   map[string]any `json:"newData,omitempty"`
	Changes   map[string]any `json:"changes,omitempty"`
	Record    map[string]any `json:"record,omitempty"`
}

// CallbackDelivery is an immutable queued HTTP notification.
type CallbackDelivery struct {
	ID             string
	CollectionID   string
	CollectionName string
	RecordID       string
	Action         string
	Endpoint       string
	Body           []byte
	EnqueuedAt     time.Time
}

// CallbackDispatcher delivers record callbacks.
//
// Each collection has one FIFO worker. Consequently, all notifications for
// records in the same collection are delivered in enqueue order; in particular,
// multiple changes to the same record cannot overtake each other even when an
// earlier delivery is being retried.
type CallbackDispatcher struct {
	client     *http.Client
	maxRetries int
	backoff    []time.Duration
	logger     *slog.Logger

	mu        sync.Mutex
	queues    map[string]*callbackCollectionQueue
	wg        sync.WaitGroup
	closed    atomic.Bool
	closeOnce sync.Once
}

func NewCallbackDispatcher() *CallbackDispatcher {
	return &CallbackDispatcher{
		client: &http.Client{
			Timeout: defaultCallbackHTTPTimeout,
		},
		maxRetries: defaultCallbackMaxRetries,
		backoff:    append([]time.Duration(nil), defaultCallbackBackoff...),
		logger:     slog.Default(),
		queues:     make(map[string]*callbackCollectionQueue),
	}
}

// ConfigureRetry overrides the retry policy. It is intended mainly for tests
// and embedders that need deterministic short backoff intervals.
func (d *CallbackDispatcher) ConfigureRetry(maxRetries int, intervals ...time.Duration) {
	if maxRetries >= 0 {
		d.maxRetries = maxRetries
	}
	if len(intervals) > 0 {
		d.backoff = append([]time.Duration(nil), intervals...)
	}
}

// SetLogger replaces the dispatcher logger.
func (d *CallbackDispatcher) SetLogger(logger *slog.Logger) {
	if logger != nil {
		d.logger = logger
	}
}

// Enqueue adds a delivery to its collection FIFO queue without performing
// network I/O on the calling write path.
func (d *CallbackDispatcher) Enqueue(job *CallbackDelivery) {
	if d == nil || job == nil || job.Endpoint == "" || len(job.Body) == 0 {
		return
	}

	d.mu.Lock()
	if d.closed.Load() {
		d.mu.Unlock()
		return
	}

	queue := d.queues[job.CollectionID]
	if queue == nil {
		queue = newCallbackCollectionQueue()
		d.queues[job.CollectionID] = queue
		d.wg.Add(1)
		go d.runCollectionQueue(queue)
	}
	d.mu.Unlock()

	if !queue.enqueue(job) {
		d.logger.Warn("Dropping record callback because its collection queue is closed",
			slog.String("collectionId", job.CollectionID),
			slog.String("recordId", job.RecordID),
		)
	}
}

// PurgeCollection removes all currently queued deliveries for a collection
// and cancels an in-flight delivery attempt.
func (d *CallbackDispatcher) PurgeCollection(collectionID string) {
	d.mu.Lock()
	queue := d.queues[collectionID]
	d.mu.Unlock()

	if queue != nil {
		queue.purge()
	}
}

// RemoveCollection closes and removes a collection queue, for example after
// the collection itself has been deleted.
func (d *CallbackDispatcher) RemoveCollection(collectionID string) {
	d.mu.Lock()
	queue := d.queues[collectionID]
	delete(d.queues, collectionID)
	d.mu.Unlock()

	if queue != nil {
		queue.close()
	}
}

// PendingCount returns the number of jobs currently in a collection queue,
// including the job being delivered.
func (d *CallbackDispatcher) PendingCount(collectionID string) int {
	d.mu.Lock()
	queue := d.queues[collectionID]
	d.mu.Unlock()

	if queue == nil {
		return 0
	}

	return queue.pendingCount()
}

// Close stops all queue workers and cancels active HTTP requests. Queued jobs
// that have not been delivered are discarded.
func (d *CallbackDispatcher) Close() {
	d.closeOnce.Do(func() {
		d.closed.Store(true)
	})

	d.mu.Lock()
	queues := make([]*callbackCollectionQueue, 0, len(d.queues))
	for _, queue := range d.queues {
		queues = append(queues, queue)
	}
	d.mu.Unlock()

	for _, queue := range queues {
		queue.close()
	}

	d.wg.Wait()

	d.mu.Lock()
	d.queues = make(map[string]*callbackCollectionQueue)
	d.mu.Unlock()
}

func (d *CallbackDispatcher) runCollectionQueue(queue *callbackCollectionQueue) {
	defer d.wg.Done()

	for {
		select {
		case <-queue.wake:
		case <-queue.runCtx.Done():
			return
		}

		for {
			queue.mu.Lock()
			if queue.stopped || len(queue.jobs) == 0 {
				queue.mu.Unlock()
				break
			}
			job := queue.jobs[0]
			ctx := queue.deliveryCtx
			queue.mu.Unlock()

			if err := d.deliverWithRetry(ctx, job); err != nil {
				d.logger.Error("Record callback delivery failed after retries",
					slog.String("collectionId", job.CollectionID),
					slog.String("collectionName", job.CollectionName),
					slog.String("recordId", job.RecordID),
					slog.String("action", job.Action),
					slog.String("endpoint", job.Endpoint),
					slog.Any("error", err),
				)
			}

			queue.mu.Lock()
			if queue.stopped {
				queue.mu.Unlock()
				return
			}
			if len(queue.jobs) > 0 && queue.jobs[0] == job {
				queue.jobs = queue.jobs[1:]
			}
			queue.mu.Unlock()
		}
	}
}

func (d *CallbackDispatcher) deliverWithRetry(ctx context.Context, job *CallbackDelivery) error {
	attempts := d.maxRetries + 1
	if attempts < 1 {
		attempts = 1
	}

	var lastErr error

	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			delayIndex := attempt - 1
			if delayIndex >= len(d.backoff) {
				delayIndex = len(d.backoff) - 1
			}

			delay := time.Duration(0)
			if delayIndex >= 0 && delayIndex < len(d.backoff) {
				delay = d.backoff[delayIndex]
			}

			if delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return context.Cause(ctx)
				case <-timer.C:
				}
			}
		}

		req, err := http.NewRequestWithContext(
			ctx,
			http.MethodPost,
			job.Endpoint,
			bytes.NewReader(job.Body),
		)
		if err != nil {
			lastErr = err
		} else {
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
			req.Header.Set("User-Agent", "PocketBase-RecordCallback/1.0")
			req.Header.Set("X-PocketBase-Event", "record."+job.Action)
			req.Header.Set("X-PocketBase-Action", job.Action)
			req.Header.Set("X-PocketBase-Delivery-Id", job.ID)

			resp, err := d.client.Do(req)
			if err != nil {
				lastErr = err
			} else {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, defaultCallbackResponseLimit))
				_ = resp.Body.Close()

				if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
					return nil
				}

				lastErr = fmt.Errorf("unexpected HTTP status %s", resp.Status)
			}
		}

		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
	}

	return fmt.Errorf("callback %s for record %s/%s failed after %d attempt(s): %w",
		job.Endpoint, job.CollectionID, job.RecordID, attempts, lastErr,
	)
}

type callbackCollectionQueue struct {
	wake      chan struct{}
	runCtx    context.Context
	runCancel context.CancelFunc

	mu             sync.Mutex
	jobs           []*CallbackDelivery
	deliveryCtx    context.Context
	deliveryCancel context.CancelFunc
	stopped        bool
}

func newCallbackCollectionQueue() *callbackCollectionQueue {
	runCtx, runCancel := context.WithCancel(context.Background())
	deliveryCtx, deliveryCancel := context.WithCancel(runCtx)

	return &callbackCollectionQueue{
		wake:           make(chan struct{}, 1),
		runCtx:         runCtx,
		runCancel:      runCancel,
		deliveryCtx:    deliveryCtx,
		deliveryCancel: deliveryCancel,
	}
}

func (q *callbackCollectionQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *callbackCollectionQueue) enqueue(job *CallbackDelivery) bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.stopped {
		return false
	}

	q.jobs = append(q.jobs, job)
	q.signal()
	return true
}

func (q *callbackCollectionQueue) purge() {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.jobs = nil
	if q.deliveryCancel != nil {
		q.deliveryCancel()
	}
	q.deliveryCtx, q.deliveryCancel = context.WithCancel(q.runCtx)
	q.signal()
}

func (q *callbackCollectionQueue) close() {
	q.mu.Lock()
	q.stopped = true
	q.jobs = nil
	if q.runCancel != nil {
		q.runCancel()
	}
	if q.deliveryCancel != nil {
		q.deliveryCancel()
	}
	q.mu.Unlock()

	q.signal()
}

func (q *callbackCollectionQueue) pendingCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.jobs)
}

func (app *BaseApp) registerRecordCallbackHooks() {
	dispatcher := app.CallbackDispatcher()

	app.OnBootstrap().Bind(&hook.Handler[*BootstrapEvent]{
		Id:       recordCallbackHookId + "__logger",
		Priority: 1000,
		Func: func(e *BootstrapEvent) error {
			err := e.Next()
			dispatcher.SetLogger(app.Logger())
			return err
		},
	})

	app.OnTerminate().Bind(&hook.Handler[*TerminateEvent]{
		Id: recordCallbackHookId + "__close",
		Func: func(e *TerminateEvent) error {
			dispatcher.Close()
			return e.Next()
		},
	})

	recordHook := func(action string) *hook.Handler[*RecordEvent] {
		return &hook.Handler[*RecordEvent]{
			Id:       recordCallbackHookId + "__record_" + action,
			Priority: 1000,
			Func: func(e *RecordEvent) error {
				app.enqueueRecordCallback(e, action)
				return e.Next()
			},
		}
	}

	app.OnRecordAfterCreateSuccess().Bind(recordHook(ModelEventTypeCreate))
	app.OnRecordAfterUpdateSuccess().Bind(recordHook(ModelEventTypeUpdate))
	app.OnRecordAfterDeleteSuccess().Bind(recordHook(ModelEventTypeDelete))

	// Capture the previously configured URL before the collection update
	// is persisted so clearing the URL can purge the old queue.
	app.OnCollectionUpdate().Bind(&hook.Handler[*CollectionEvent]{
		Id:       recordCallbackHookId + "__collection_old_url",
		Priority: -1000,
		Func: func(e *CollectionEvent) error {
			if !e.Collection.IsNew() {
				oldCollection := &Collection{}
				if err := e.App.ModelQuery(oldCollection).
					Model(e.Collection.LastSavedPK(), oldCollection); err == nil {
					e.Collection.callbackPreviousURL = strings.TrimSpace(oldCollection.CallbackURL)
				} else {
					e.App.Logger().Warn("Failed to load previous collection callback URL",
						slog.String("collectionId", e.Collection.Id),
						slog.Any("error", err),
					)
				}
			}

			return e.Next()
		},
	})

	app.OnCollectionAfterUpdateSuccess().Bind(&hook.Handler[*CollectionEvent]{
		Id:       recordCallbackHookId + "__collection_disabled",
		Priority: 1000,
		Func: func(e *CollectionEvent) error {
			newURL := strings.TrimSpace(e.Collection.CallbackURL)
			oldURL := strings.TrimSpace(e.Collection.callbackPreviousURL)

			if oldURL != "" && newURL == "" {
				dispatcher.PurgeCollection(e.Collection.Id)
				e.App.Logger().Info("Cleared pending record callbacks after callback was disabled",
					slog.String("collectionId", e.Collection.Id),
					slog.String("collectionName", e.Collection.Name),
				)
			}

			return e.Next()
		},
	})

	app.OnCollectionAfterDeleteSuccess().Bind(&hook.Handler[*CollectionEvent]{
		Id: recordCallbackHookId + "__collection_deleted",
		Func: func(e *CollectionEvent) error {
			dispatcher.RemoveCollection(e.Collection.Id)
			return e.Next()
		},
	})
}

func (app *BaseApp) enqueueRecordCallback(e *RecordEvent, action string) {
	defer func() {
		if recovered := recover(); recovered != nil {
			app.Logger().Error("Panic while preparing record callback",
				slog.String("action", action),
				slog.Any("panic", recovered),
			)
		}
	}()

	record := e.Record
	if record == nil || record.Collection() == nil {
		return
	}

	collection := record.Collection()
	endpoint := strings.TrimSpace(collection.CallbackURL)
	if endpoint == "" {
		return
	}

	before := callbackRecordFieldSnapshot(record.Original())
	after := callbackRecordFieldSnapshot(record)

	switch action {
	case ModelEventTypeCreate:
		before = map[string]any{}
	case ModelEventTypeDelete:
		after = nil
	}

	changed := diffCallbackFields(before, after)
	recordID := cast.ToString(record.Id)
	if recordID == "" {
		recordID = cast.ToString(record.PK())
	}

	payload := CallbackPayload{
		DeliveryID:     security.PseudorandomString(16),
		Event:          "record." + action,
		Action:         action,
		Type:           action,
		CollectionID:   collection.Id,
		CollectionName: collection.Name,
		Collection:     collection.Name,
		RecordID:       recordID,
		ID:             recordID,
		Before:         before,
		After:          after,
		Changed:        changed,
		Changes:        changed,
		Timestamp:      time.Now().UTC(),

		Old:       before,
		New:       after,
		Previous:  before,
		Current:   after,
		OldRecord: before,
		NewRecord: after,
		OldData:   before,
		NewData:   after,
	}

	if action == ModelEventTypeDelete {
		payload.Record = before
	} else {
		payload.Record = after
	}

	body, err := json.Marshal(payload, json.Deterministic(true))
	if err != nil {
		app.Logger().Warn("Failed to encode record callback payload",
			slog.String("collectionId", collection.Id),
			slog.String("recordId", recordID),
			slog.Any("error", err),
		)
		return
	}

	app.CallbackDispatcher().Enqueue(&CallbackDelivery{
		ID:             payload.DeliveryID,
		CollectionID:   collection.Id,
		CollectionName: collection.Name,
		RecordID:       recordID,
		Action:         action,
		Endpoint:       endpoint,
		Body:           body,
		EnqueuedAt:     time.Now().UTC(),
	})
}

func callbackRecordFieldSnapshot(record *Record) map[string]any {
	if record == nil {
		return map[string]any{}
	}

	fields, err := record.dbExport()
	if err == nil {
		return fields
	}

	return record.FieldsData()
}

func diffCallbackFields(before, after map[string]any) map[string]any {
	changed := make(map[string]any)

	for key, newValue := range after {
		oldValue, exists := before[key]
		if !exists || !reflect.DeepEqual(oldValue, newValue) {
			changed[key] = newValue
		}
	}

	for key, oldValue := range before {
		if _, exists := after[key]; !exists {
			changed[key] = oldValue
		}
	}

	return changed
}
