// The API returns decrypted plaintext to the authorized application/UI.
// The encryption boundary is the database and its exports/backups.
export function view(props) {
    return t.div({ className: "record-field-view field-type-encrypted" }, () => {
        const value = props.record[props.field.name] || "";

        if (value == "") {
            return t.span({ className: "missing-value" });
        }

        if (props.short) {
            return t.span({
                className: "txt txt-ellipsis",
                textContent: app.utils.truncate(value),
            });
        }

        return value;
    });
}
