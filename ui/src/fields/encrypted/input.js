export function input(props) {
    const uniqueId = "encrypted_" + app.utils.randomString();

    return t.div(
        { className: "record-field-input field-type-encrypted" },
        t.div(
            { className: "fields" },
            t.div(
                { className: "field" },
                t.label(
                    { htmlFor: uniqueId },
                    t.i({
                        className: "ri-lock-2-line",
                        ariaHidden: true,
                    }),
                    t.span({ className: "txt" }, () => props.field.name),
                ),
                t.div(
                    { className: "autoexpand-wrapper" },
                    t.textarea({
                        id: uniqueId,
                        rows: 1,
                        name: () => props.field.name,
                        required: () => !!props.field.required,
                        placeholder: "Stored encrypted; shown after authorized reads",
                        value: () => props.record[props.field.name] || "",
                        oninput: (e) => (props.record[props.field.name] = e.target.value || ""),
                    }),
                    t.div(
                        { className: "input" },
                        () => props.record[props.field.name],
                        // Preserve the textarea height measurement for long values.
                        " ",
                    ),
                ),
            ),
        ),
        () => {
            if (!props.field.help) {
                return null;
            }

            return t.div({ className: "field-help" }, props.field.help);
        },
    );
}
