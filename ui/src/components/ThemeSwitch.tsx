import { useId, useState } from "react";
import { Select } from "@/components/ui/input";
import { applyTheme, readTheme, type Theme } from "@/lib/themePref";

/** ThemeSwitch overrides the computer's light or dark setting. */
export function ThemeSwitch() {
  const id = useId();
  const [theme, setTheme] = useState(readTheme);
  return (
    <div className="flex items-center gap-2 text-sm">
      <label htmlFor={id} className="text-muted">
        Theme
      </label>
      <Select
        id={id}
        className="h-8"
        value={theme}
        onChange={(e) => {
          const next = e.target.value as Theme;
          setTheme(next);
          applyTheme(next);
        }}
      >
        <option value="system">System</option>
        <option value="light">Light</option>
        <option value="dark">Dark</option>
      </Select>
    </div>
  );
}
