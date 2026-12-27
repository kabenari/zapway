// A browser preference, not user or gateway data: light, dark, or whatever the
// computer says. rules.test.ts allows localStorage here; public/theme.js reads
// the same key before the page paints.
const KEY = "zapway.theme";

export type Theme = "system" | "light" | "dark";

/** readTheme reports the remembered choice; "system" when there is none. */
export function readTheme(): Theme {
  try {
    const v = localStorage.getItem(KEY);
    return v === "light" || v === "dark" ? v : "system";
  } catch {
    return "system";
  }
}

/** applyTheme shows theme now and remembers it. "system" forgets the choice. */
export function applyTheme(theme: Theme): void {
  if (theme === "system") delete document.documentElement.dataset.theme;
  else document.documentElement.dataset.theme = theme;
  try {
    if (theme === "system") localStorage.removeItem(KEY);
    else localStorage.setItem(KEY, theme);
  } catch {
    // Private mode or blocked storage: the choice lasts until reload.
  }
}
