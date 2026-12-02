import { createSignal } from "solid-js";

/** A theme the tokens define. */
export type Theme = "dark" | "light";
/** What the operator picked: a theme, or whatever the system prefers. */
export type ThemeChoice = Theme | "system";

const STORAGE_KEY = "anvil.theme";
const prefersLight = window.matchMedia("(prefers-color-scheme: light)");

// Storage can throw (private mode, blocked cookies); the choice then lasts for the page.
function stored(): ThemeChoice {
  try {
    const value = localStorage.getItem(STORAGE_KEY);
    return value === "dark" || value === "light" ? value : "system";
  } catch {
    return "system";
  }
}

const system = (): Theme => (prefersLight.matches ? "light" : "dark");

const [choice, setChoice] = createSignal<ThemeChoice>(stored());
const [theme, setResolved] = createSignal<Theme>(choice() === "system" ? system() : (choice() as Theme));

/** The saved choice. System is the default. */
export { choice as themeChoice };
/** The theme on screen. index.html applies it before first paint. */
export { theme };

function apply(next: Theme): void {
  setResolved(next);
  document.documentElement.dataset.theme = next;
  // The browser chrome around the page (the phone status bar, the tab strip)
  // takes the page background, read from the tokens so no colour lives here.
  const bg = getComputedStyle(document.documentElement).getPropertyValue("--bg").trim();
  if (bg) document.querySelector('meta[name="theme-color"]')?.setAttribute("content", bg);
}

prefersLight.addEventListener("change", () => {
  if (choice() === "system") apply(system());
});
// The stylesheet is loaded by the time this module runs, so --bg is readable.
apply(theme());

export function setTheme(next: ThemeChoice): void {
  setChoice(next);
  apply(next === "system" ? system() : next);
  try {
    if (next === "system") localStorage.removeItem(STORAGE_KEY);
    else localStorage.setItem(STORAGE_KEY, next);
  } catch {
    // Not persisted; nothing else to do.
  }
}
