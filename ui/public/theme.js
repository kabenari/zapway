/* global document, localStorage */
// Runs before the page paints, so a stored light or dark choice never flashes
// the other one. A file, not inline: the content security policy stays as it is.
(function () {
  try {
    var theme = localStorage.getItem("zapway.theme");
    if (theme === "light" || theme === "dark") document.documentElement.dataset.theme = theme;
  } catch {
    // Blocked storage: the computer's setting applies.
  }
})();
