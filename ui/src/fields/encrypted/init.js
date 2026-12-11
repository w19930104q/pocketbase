import { input } from "./input";
import { settings } from "./settings";
import { view } from "./view";

window.app = window.app || {};
window.app.fieldTypes = window.app.fieldTypes || {};
window.app.fieldTypes.encrypted = {
    icon: "ri-lock-2-line",
    label: "Encrypted text",
    settings,
    input,
    view,
    // Encrypted columns use randomized AES-GCM envelopes and cannot be compared
    // with SQL LIKE or other filter operators.
    filterModifiers: () => [],
    dummyData: () => "encrypted sample",
};
