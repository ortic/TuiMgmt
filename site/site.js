// Copy buttons of the command lines, and links to a question of the FAQ
// open it. The page works without JavaScript; only the buttons need it.
(() => {
  "use strict";

  for (const button of document.querySelectorAll("button.copy")) {
    button.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(button.dataset.copy);
        button.textContent = "Copied";
      } catch {
        button.textContent = "Select it";
      }
      setTimeout(() => { button.textContent = "Copy"; }, 1500);
    });
  }
  if (!navigator.clipboard) {
    for (const button of document.querySelectorAll("button.copy")) button.hidden = true;
  }

  function openTarget() {
    const el = location.hash && document.getElementById(location.hash.slice(1));
    if (el && el.tagName === "DETAILS") el.open = true;
  }
  addEventListener("hashchange", openTarget);
  openTarget();
})();
