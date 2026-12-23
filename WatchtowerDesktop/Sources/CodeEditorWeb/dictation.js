// Tells the app whether the page's focus is where macOS dictation can type
// (`editable {on}`, see index.html), so it shows its mic only then. Only the
// change is posted, never the text.
/* exported wtDictation */
function wtDictation(editor, post) {
  var last = false;

  function takesText(el) {
    if (!el || el.disabled || el.readOnly) { return false; }
    // Monaco's own input stays focusable in a read-only editor and in one
    // without a file.
    if (el.classList.contains("inputarea") || el.classList.contains("native-edit-context")) {
      return !!editor.getModel() && !editor.getOption(monaco.editor.EditorOption.readOnly);
    }
    if (el.tagName === "INPUT") { return ["text", "search", "url", "email", "tel", "number"].indexOf(el.type) >= 0; }
    return el.tagName === "TEXTAREA" || el.isContentEditable;
  }

  function report(el) {
    var on = takesText(el);
    if (on === last) { return; }
    last = on;
    post({ type: "editable", on: on });
  }

  // `focus` and `blur` rather than `focusin` and `focusout`: WebKit sends
  // only these when the window gets the keyboard back or loses it. The
  // element stays active when the page only loses the keyboard, and so does
  // the report: the app knows which view has the keyboard, and its mic's own
  // popover takes it for a while.
  document.addEventListener("focus", function () { report(document.activeElement); }, true);
  document.addEventListener("blur", function (e) { report(e.relatedTarget || document.activeElement); }, true);
  editor.onDidChangeModel(function () { report(document.activeElement); });
  editor.onDidChangeConfiguration(function () { report(document.activeElement); });
}
