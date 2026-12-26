// The only thing the UI keeps in the browser: whether the sidebar is collapsed.
// It holds no user or gateway data. rules.test.ts allows localStorage here only.
const KEY = "zapway.sidebar";

/** readCollapsed reports the remembered choice; false when storage is unavailable. */
export function readCollapsed(): boolean {
  try {
    return localStorage.getItem(KEY) === "collapsed";
  } catch {
    return false;
  }
}

/** saveCollapsed remembers the choice, and does nothing when storage is unavailable. */
export function saveCollapsed(collapsed: boolean): void {
  try {
    localStorage.setItem(KEY, collapsed ? "collapsed" : "open");
  } catch {
    // Private mode or blocked storage: the choice lasts until reload.
  }
}
