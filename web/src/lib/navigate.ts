/** Loads a page afresh, which drops every cached row of the previous session. */
export function loadPage(path: string) {
  window.location.assign(path);
}
