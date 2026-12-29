/*
 * coon one-page site enhancements.
 * Progressive enhancement only: tabs, copy buttons and the mock playground work
 * over HTML that is already usable without JavaScript. No network requests and
 * no HTML injection; text is written with textContent only.
 */
(function () {
  "use strict";

  document.documentElement.classList.add("js");

  var SAMPLES = {
    init:
      "$ coon init --server work --project acme --envs dev=.dev.vars,prod=.env\n" +
      "  created .coon (project acme; dev -> .dev.vars, prod -> .env)\n" +
      "  next: coon app add api",
    sync:
      "$ coon app add api\n" +
      "  declared app api; wrote .coon.api\n" +
      "$ coon sync\n" +
      "  api -> .dev.vars   (rev 3)\n" +
      "  hand-written values kept under \"# coon:local\"",
    push:
      "$ coon push\n" +
      "  pushed api/dev     (rev 4)\n" +
      "  audit: env_write recorded (metadata only, no values)",
    resolve:
      "$ coon push\n" +
      "  conflict: server is at rev 5, your copy is based on rev 4\n" +
      "  wrote .coon.api.conflict-resolve\n" +
      "$ coon resolve api --take local\n" +
      "  resolved api/dev   (rev 6)",
    chat:
      "$ coon chat create --ttl 10m\n" +
      "  created room; expires in 10m, max 8 members\n" +
      "$ coon chat join <room-id>\n" +
      "  joined; ephemeral keys generated in memory for this session\n" +
      "  alice: mock message — nothing was sent anywhere"
  };

  function setupTabs() {
    var groups = document.querySelectorAll("[data-tabs]");
    groups.forEach(function (group) {
      var tabs = Array.prototype.slice.call(group.querySelectorAll('[role="tab"]'));
      if (tabs.length === 0) return;

      function select(nextTab, moveFocus) {
        tabs.forEach(function (tab) {
          var selected = tab === nextTab;
          tab.setAttribute("aria-selected", selected ? "true" : "false");
          tab.tabIndex = selected ? 0 : -1;
          var panelId = tab.getAttribute("aria-controls");
          var panel = panelId ? document.getElementById(panelId) : null;
          if (panel) panel.hidden = !selected;
        });
        if (moveFocus) nextTab.focus();
      }

      tabs.forEach(function (tab, index) {
        tab.addEventListener("click", function () {
          select(tab, false);
        });
        tab.addEventListener("keydown", function (event) {
          var nextIndex = -1;
          if (event.key === "ArrowRight" || event.key === "ArrowDown") {
            nextIndex = (index + 1) % tabs.length;
          } else if (event.key === "ArrowLeft" || event.key === "ArrowUp") {
            nextIndex = (index - 1 + tabs.length) % tabs.length;
          } else if (event.key === "Home") {
            nextIndex = 0;
          } else if (event.key === "End") {
            nextIndex = tabs.length - 1;
          }
          if (nextIndex >= 0) {
            event.preventDefault();
            select(tabs[nextIndex], true);
          }
        });
      });

      var initial =
        tabs.filter(function (tab) {
          return tab.getAttribute("aria-selected") === "true";
        })[0] || tabs[0];
      select(initial, false);
    });
  }

  function legacyCopy(text) {
    var area = document.createElement("textarea");
    area.value = text;
    area.setAttribute("readonly", "");
    area.style.position = "fixed";
    area.style.top = "0";
    area.style.left = "0";
    area.style.opacity = "0";
    document.body.appendChild(area);
    area.select();
    var ok = false;
    try {
      ok = document.execCommand("copy");
    } catch (error) {
      ok = false;
    }
    area.remove();
    return ok;
  }

  function copyText(text) {
    if (navigator.clipboard && window.isSecureContext) {
      return navigator.clipboard.writeText(text).then(
        function () {
          return true;
        },
        function () {
          return legacyCopy(text);
        }
      );
    }
    return Promise.resolve(legacyCopy(text));
  }

  function setupCopyButtons() {
    var buttons = document.querySelectorAll("[data-copy-target]");
    buttons.forEach(function (button) {
      var targetId = button.getAttribute("data-copy-target");
      var target = targetId ? document.getElementById(targetId) : null;
      if (!target) return;

      button.hidden = false;
      var status = button.parentElement
        ? button.parentElement.querySelector(".copy-status")
        : null;
      var resetTimer = 0;

      button.addEventListener("click", function () {
        var text = target.textContent || "";
        copyText(text).then(function (ok) {
          button.textContent = ok ? "Copied" : "Copy";
          if (status) {
            status.textContent = ok
              ? "Command copied to clipboard"
              : "Copy failed; select the command and copy it manually";
          }
          window.clearTimeout(resetTimer);
          resetTimer = window.setTimeout(function () {
            button.textContent = "Copy";
            if (status) status.textContent = "";
          }, 1800);
        });
      });
    });
  }

  function setupPlayground() {
    var root = document.querySelector("[data-playground]");
    if (!root) return;
    var output = root.querySelector("#playground-output");
    var chips = Array.prototype.slice.call(root.querySelectorAll("[data-sample]"));
    if (!output || chips.length === 0) return;

    chips.forEach(function (chip) {
      chip.addEventListener("click", function () {
        var name = chip.getAttribute("data-sample");
        if (!name || !Object.prototype.hasOwnProperty.call(SAMPLES, name)) return;
        output.textContent = SAMPLES[name];
        chips.forEach(function (other) {
          other.setAttribute("aria-pressed", other === chip ? "true" : "false");
        });
      });
    });
  }

  function init() {
    setupTabs();
    setupCopyButtons();
    setupPlayground();
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
