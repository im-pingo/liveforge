// Console color theme preference. Dark is the default; the choice persists in
// localStorage and is reflected on the root element's data-theme attribute so
// CSS can switch palettes without re-rendering any view.
var CONSOLE_THEME_STORAGE_KEY = "liveforge.console.theme";
var CONSOLE_THEMES = ["dark", "light"];

function consoleStoredTheme() {
  try {
    var stored = localStorage.getItem(CONSOLE_THEME_STORAGE_KEY);
    if (stored && CONSOLE_THEMES.indexOf(stored) !== -1) return stored;
  } catch (_) {}
  return "";
}

function consoleTheme() {
  var stored = consoleStoredTheme();
  if (stored) return stored;
  try {
    if (window.matchMedia && window.matchMedia("(prefers-color-scheme: light)").matches) return "light";
  } catch (_) {}
  return "dark";
}

function consoleApplyTheme(theme) {
  if (CONSOLE_THEMES.indexOf(theme) === -1) theme = "dark";
  document.documentElement.setAttribute("data-theme", theme);
  var button = document.getElementById("btn-theme");
  if (button) {
    var next = theme === "dark" ? "light" : "dark";
    var label = theme === "dark" ? "Switch to light theme" : "Switch to dark theme";
    button.textContent = theme === "dark" ? "☀" : "☾";
    button.setAttribute("aria-label", consoleText(label));
    button.setAttribute("title", consoleText(label));
    button.setAttribute("aria-pressed", theme === "light" ? "true" : "false");
    button.setAttribute("data-theme-next", next);
  }
}

function setConsoleTheme(theme) {
  if (CONSOLE_THEMES.indexOf(theme) === -1) theme = "dark";
  try {
    localStorage.setItem(CONSOLE_THEME_STORAGE_KEY, theme);
  } catch (_) {}
  consoleApplyTheme(theme);
}

function toggleConsoleTheme() {
  setConsoleTheme(consoleTheme() === "dark" ? "light" : "dark");
}

function initializeConsoleTheme() {
  consoleApplyTheme(consoleTheme());
  var button = document.getElementById("btn-theme");
  if (button) {
    button.addEventListener("click", toggleConsoleTheme);
  }
  document.addEventListener("console-language-change", function () {
    consoleApplyTheme(consoleTheme());
  });
}
