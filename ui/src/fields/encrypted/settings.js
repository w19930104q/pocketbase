export function settings(props) {
    const uniqueId = "f_encrypted_" + app.utils.randomString();

    return app.components.fieldSettings(props, {
        content: () =>
            t.div(
                { className: "grid sm" },
                t.div(
                    { className: "col-sm-6" },
                    t.div(
                        { className: "field" },
                        t.label(
                            { htmlFor: uniqueId + ".min" },
                            t.span({ className: "txt" }, "Min length"),
                            t.i({
                                className: "ri-information-line link-hint",
                                ariaDescription: app.attrs.tooltip("Clear the field or set it to 0 for no minimum."),
                            }),
                        ),
                        t.input({
                            type: "number",
                            id: uniqueId + ".min",
                            name: () => `fields.${props.fieldIndex}.min`,
                            step: 1,
                            min: 0,
                            max: Number.MAX_SAFE_INTEGER,
                            placeholder: "No min limit",
                            value: () => props.field.min || "",
                            oninput: (e) => {
                                if (e.target.value?.length > 1 && e.target.value[0] == "0") {
                                    return;
                                }
                                props.field.min = parseInt(e.target.value, 10);
                            },
                            onchange: (e) => {
                                props.field.min = null;
                                props.field.min = parseInt(e.target.value, 10);
                            },
                        }),
                    ),
                ),
                t.div(
                    { className: "col-sm-6" },
                    t.div(
                        { className: "field" },
                        t.label(
                            { htmlFor: uniqueId + ".max" },
                            t.span({ className: "txt" }, "Max length"),
                            t.i({
                                className: "ri-information-line link-hint",
                                ariaDescription: app.attrs.tooltip(
                                    "Clear the field or set it to 0 to use the default 5000 character limit.",
                                ),
                            }),
                        ),
                        t.input({
                            type: "number",
                            id: uniqueId + ".max",
                            name: () => `fields.${props.fieldIndex}.max`,
                            step: 1,
                            min: () => props.field.min || 0,
                            max: Number.MAX_SAFE_INTEGER,
                            placeholder: "Default to max 5000 characters",
                            value: () => props.field.max || "",
                            oninput: (e) => {
                                if (e.target.value?.length > 1 && e.target.value[0] == "0") {
                                    return;
                                }
                                props.field.max = parseInt(e.target.value, 10);
                            },
                            onchange: (e) => {
                                props.field.max = null;
                                props.field.max = parseInt(e.target.value, 10);
                            },
                        }),
                    ),
                ),
                t.div(
                    { className: "col-sm-6" },
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: uniqueId + ".pattern" }, t.span({ className: "txt" }, "Validation pattern")),
                        t.input({
                            type: "text",
                            id: uniqueId + ".pattern",
                            name: () => `fields.${props.fieldIndex}.pattern`,
                            value: () => props.field.pattern || "",
                            oninput: (e) => (props.field.pattern = e.target.value),
                        }),
                        t.div({ className: "field-help" }, "Ex. ", t.code(null, "^[A-Za-z0-9_]+$")),
                    ),
                ),
                t.div(
                    { className: "col-sm-6" },
                    t.div(
                        { className: "field" },
                        t.label(
                            { htmlFor: uniqueId + ".keyEnv" },
                            t.span({ className: "txt" }, "Key environment"),
                            t.i({
                                className: "ri-information-line link-hint",
                                ariaDescription: app.attrs.tooltip(
                                    "Optional environment variable name containing the AES key. Leave empty to use the app encryption environment or PB_ENCRYPTION_KEY.",
                                ),
                            }),
                        ),
                        t.input({
                            type: "text",
                            id: uniqueId + ".keyEnv",
                            name: () => `fields.${props.fieldIndex}.keyEnv`,
                            spellcheck: false,
                            placeholder: "PB_ENCRYPTION_KEY",
                            value: () => props.field.keyEnv || "",
                            oninput: (e) => (props.field.keyEnv = e.target.value),
                        }),
                    ),
                ),
                t.div(
                    { className: "col-sm-12" },
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: uniqueId + ".help" }, "Help text"),
                        t.input({
                            type: "text",
                            id: uniqueId + ".help",
                            name: () => `fields.${props.fieldIndex}.help`,
                            value: () => props.field.help || "",
                            oninput: (e) => (props.field.help = e.target.value),
                        }),
                    ),
                ),
                t.div(
                    { className: "col-sm-12" },
                    t.div(
                        { className: "field-help", style: { display: "flex", gap: "8px", alignItems: "flex-start" } },
                        t.i({ className: "ri-lock-2-line", "aria-hidden": true }),
                        t.span(
                            "Values are encrypted with AES-256-GCM before storage. Database files, SQL exports and backups contain only ciphertext; filters and sorting are disabled for encrypted fields.",
                        ),
                    ),
                ),
            ),
        footer: () => [
            t.div(
                { className: "field" },
                t.input({
                    className: "sm",
                    type: "checkbox",
                    id: uniqueId + ".required",
                    name: () => `fields.${props.fieldIndex}.required`,
                    checked: () => !!props.field.required,
                    onchange: (e) => (props.field.required = e.target.checked),
                }),
                t.label(
                    { htmlFor: uniqueId + ".required" },
                    t.span({ className: "txt" }, "Required"),
                    t.small({ className: "txt-hint" }, "(!='')"),
                ),
            ),
        ],
    });
}
