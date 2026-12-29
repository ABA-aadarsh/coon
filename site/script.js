/*
 * coon one-page site enhancements.
 * Progressive enhancement only: tabs, copy buttons and the mock playground work
 * over HTML that is already usable without JavaScript. No network requests and
 * no HTML injection; text is written with textContent only.
 */
(function () {
  "use strict";

  document.documentElement.classList.add("js");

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

  /* Mock terminal: commands change an in-memory project. Nothing leaves the page. */
  function setupPlayground() {
    var root = document.querySelector("[data-playground]");
    if (!root) return;
    var output = root.querySelector("#playground-output");
    var form = root.querySelector("#playground-form");
    var input = root.querySelector("#playground-input");
    var prompt = root.querySelector("#playground-prompt");
    var editor = root.querySelector("#playground-file");
    var ghost = root.querySelector("#playground-ghost");
    var list = root.querySelector("#playground-suggest");
    var matches = [], picked = 0, browsing = false;
    var tabs = root.querySelector("#playground-files");
    var teammate = root.querySelector("#playground-teammate");
    var reset = root.querySelector("#playground-reset");
    var serverLabel = root.querySelector("#playground-server");
    var chips = Array.prototype.slice.call(root.querySelectorAll("[data-sample]"));
    var instant = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;

    var LOCAL = "# coon:local — keys below are local-only: never pushed, survive sync";
    var INIT = "coon init --server work --project acme --envs dev=.dev.vars,prod=.env";
    var CONFLICT = ".coon.api.conflict-resolve";
    var state, history = [], cursor = 0, timers = [], busy = false;

    function fresh() {
      state = {
        files: {}, open: "", chat: false, room: false, local: "DEBUG=true",
        rev: 3,
        server: { API_HOST: "localhost", API_KEY: "demo-not-a-real-key" }
      };
    }

    function print(text, kind) {
      var span = document.createElement("span");
      span.className = "pg-line" + (kind ? " pg-" + kind : "");
      span.textContent = text;
      output.appendChild(span);
      output.scrollTop = output.scrollHeight;
    }

    function serialize(values) {
      return Object.keys(values).sort().map(function (k) { return k + "=" + values[k]; }).join("\n");
    }

    function parse(text) {
      var values = {};
      text.split("\n").forEach(function (l) {
        var at = l.indexOf("=");
        if (at > 0 && l.charAt(0) !== "#") values[l.slice(0, at).trim()] = l.slice(at + 1).trim();
      });
      return values;
    }

    function split(text) {
      var at = text.indexOf("# coon:local");
      if (at < 0) return { managed: text, local: "" };
      return {
        managed: text.slice(0, at),
        local: text.slice(at).split("\n").slice(1).join("\n").trim()
      };
    }

    function render(values, rev, local) {
      return "# coon:managed app=<app-id> env=dev rev=" + rev + "\n" +
        "# generated by coon — do not edit manually; use `coon push` to stage changes\n" +
        serialize(values) + "\n" + LOCAL + "\n" + local;
    }

    /* The command a first-time visitor would most likely want next. */
    function next() {
      var f = state.files;
      if (state.chat) return "/quit";
      if (!f[".coon"]) return INIT;
      if (!f[".coon.api"]) return "coon app add api";
      if (f[CONFLICT]) return "coon resolve api --take local";
      if (!f[".dev.vars"]) return "coon sync";
      return "coon push";
    }

    /* Commands that make sense right now, most likely first. */
    function commands() {
      var f = state.files;
      if (state.chat) return [["/quit", "leave the room"]];
      var all = [];
      if (!f[".coon"]) all.push([INIT, "create the project file"]);
      else {
        if (!f[".coon.api"]) all.push(["coon app add api", "declare an app"]);
        else {
          if (f[CONFLICT]) {
            all.push(["coon resolve api --take local", "keep your values"]);
            all.push(["coon resolve api --take remote", "keep the server values"]);
          }
          all.push(["coon sync", "pull values into .dev.vars"]);
          if (f[".dev.vars"]) {
            all.push(["coon push", "upload your edits"]);
            all.push(["coon push --force", "skip the revision check"]);
          }
        }
      }
      if (state.room) all.push(["coon chat join demo-room", "join the room"]);
      all.push(["coon chat create", "open a temporary room"]);
      Object.keys(f).forEach(function (name) { all.push(["cat " + name, "show the file"]); });
      all.push(["ls", "list files"], ["help", "all commands"], ["clear", "clear the screen"], ["reset", "start over"]);
      var first = next();
      return all.sort(function (a, b) { return (b[0] === first) - (a[0] === first); });
    }

    function draw() {
      var value = input.value;
      var current = matches[picked];
      ghost.textContent = "";
      if (current && !busy) {
        var typed = document.createElement("span");
        typed.textContent = value;
        ghost.appendChild(typed);
        ghost.appendChild(document.createTextNode(current[0].slice(value.length)));
        ghost.style.transform = "translateX(" + -input.scrollLeft + "px)";
      }
      list.textContent = "";
      list.hidden = busy || state.chat || matches.length === 0 || (matches.length === 1 && matches[0][0] === value);
      matches.forEach(function (match, index) {
        var item = document.createElement("li");
        var button = document.createElement("button");
        var name = document.createElement("span");
        var about = document.createElement("small");
        button.type = "button";
        button.tabIndex = -1;
        button.className = index === picked ? "is-picked" : "";
        name.textContent = match[0];
        about.textContent = match[1];
        button.appendChild(name);
        button.appendChild(about);
        button.addEventListener("click", function () {
          input.value = match[0];
          input.focus();
          suggest();
        });
        item.appendChild(button);
        list.appendChild(item);
      });
      output.scrollTop = output.scrollHeight;
    }

    function suggest() {
      var value = input.value;
      browsing = false;
      picked = 0;
      matches = commands().filter(function (c) {
        return c[0].indexOf(value) === 0 && !(state.chat && value === "");
      }).slice(0, value ? 4 : 3);
      draw();
    }

    function refresh() {
      var names = Object.keys(state.files);
      if (names.indexOf(state.open) < 0) state.open = names[names.length - 1] || "";
      tabs.textContent = "";
      names.forEach(function (name) {
        var b = document.createElement("button");
        b.type = "button";
        b.textContent = name;
        b.setAttribute("aria-pressed", name === state.open ? "true" : "false");
        b.addEventListener("click", function () { state.open = name; refresh(); });
        tabs.appendChild(b);
      });
      editor.value = state.open ? state.files[state.open] : "";
      editor.readOnly = state.open !== ".dev.vars";
      editor.placeholder = "No files yet. Run coon init.";
      serverLabel.textContent = "server: rev " + state.rev;
      teammate.disabled = !state.files[".dev.vars"];
      prompt.textContent = state.chat ? ">" : "$";
      input.placeholder = state.chat ? "type a message, or /quit" : "";
      suggest();
    }

    function push(force) {
      var file = state.files[".dev.vars"];
      if (!file) {
        return ["error: api: open .dev.vars: no such file or directory; run `coon sync` first", "error: 1 of 1 targets failed"];
      }
      var header = /^# coon:managed app=\S+ env=\S+ rev=(\d+)/.exec(file);
      if (!header) return ["error: api: .dev.vars is not a coon-managed file", "error: 1 of 1 targets failed"];
      var parts = split(file);
      var mine = parse(parts.managed);
      if (!force && Number(header[1]) !== state.rev) {
        state.files[CONFLICT] = "# coon conflict: app=<app-id> env=dev\n<<<<<<< local (rev " + header[1] + ")\n" +
          serialize(mine) + "\n=======\n" + serialize(state.server) + "\n>>>>>>> remote (rev " + state.rev + ")";
        state.open = CONFLICT;
        return ["conflict: api diverged — resolve with: coon resolve api", "error: 1 of 1 targets failed"];
      }
      state.server = mine;
      state.rev += 1;
      state.files[".dev.vars"] = file.replace(/rev=\d+/, "rev=" + state.rev);
      state.open = ".dev.vars";
      return ["api → dev (rev " + state.rev + ")"];
    }

    function resolve(side) {
      if (!state.files[CONFLICT]) return ["error: no conflict file for api (" + CONFLICT + ")"];
      if (side !== "local" && side !== "remote") {
        return ["error: choose a resolve mode: --take local, --take remote, or --manual"];
      }
      var parts = split(state.files[".dev.vars"]);
      if (side === "local") state.server = parse(state.files[CONFLICT].split("=======\n")[0]);
      state.rev += 1;
      state.files[".dev.vars"] = render(state.server, state.rev, parts.local);
      delete state.files[CONFLICT];
      state.open = ".dev.vars";
      return ["api → .dev.vars (rev " + state.rev + ")"];
    }

    function sync() {
      if (!state.files[".coon.api"]) return ["error: no .coon.<app> files found (mock: run coon app add api)"];
      var old = state.files[".dev.vars"];
      var text = render(state.server, state.rev, old ? split(old).local : state.local);
      state.files[".dev.vars"] = text;
      state.open = ".dev.vars";
      return ["api → .dev.vars (rev " + state.rev + (old === text ? ", unchanged)" : ")")];
    }

    function execute(line) {
      if (state.chat) {
        if (line === "/quit") { state.chat = false; return ["(left the room)"]; }
        return ["you: " + line, "alice: got it (simulated reply)"];
      }
      var args = line.split(/\s+/);
      if (line === "help") {
        return ["coon init | app add api | sync | push [--force]",
          "coon resolve api --take local|remote",
          "coon chat create | chat join <room-id>",
          "ls | cat <file> | clear | reset",
          "Tab or → accepts a suggestion. ↑ ↓ pick one, or recall history when empty."];
      }
      if (line === "ls") return [Object.keys(state.files).join("  ") || "(empty)"];
      if (args[0] === "cat") {
        if (!Object.prototype.hasOwnProperty.call(state.files, args[1])) return ["cat: " + (args[1] || "") + ": No such file"];
        state.open = args[1];
        return state.files[args[1]].split("\n");
      }
      if (args[0] !== "coon") return [args[0] + ": command not found (try help)"];
      if (args[1] === "init") {
        if (state.files[".coon"]) return ["error: already inside a coon project (mock: type reset)"];
        state.files[".coon"] = "server: work\nproject: acme\nenvironments:\n  dev: .dev.vars\n  prod: .env";
        state.open = ".coon";
        return ["initialized .coon for project acme", "next steps:", "  coon app add <app>", "  coon sync"];
      }
      if (!state.files[".coon"]) return ["error: no .coon file found (run coon init first)"];
      if (args[1] === "app" && args[2] === "add") {
        if (args[3] !== "api") return ["this mock only has one app: coon app add api"];
        state.files[".coon.api"] = "app: api\nenvironment: dev\nfile: .dev.vars";
        state.open = ".coon.api";
        return ["added app api to .coon", "initialized .coon.api (dev, .dev.vars)"];
      }
      if (args[1] === "sync") return sync();
      if (args[1] === "push") return push(args[2] === "--force");
      if (args[1] === "resolve") {
        if (args[2] !== "api") return ["usage: coon resolve <app> --take local|remote"];
        return resolve(args[3] === "--take" ? args[4] : "");
      }
      if (args[1] === "chat" && args[2] === "create") {
        state.room = true;
        return ["created room demo-room", "members: you, alice (simulated)"];
      }
      if (args[1] === "chat" && args[2] === "join") {
        if (!state.room || args[3] !== "demo-room") return ["error: NOT_FOUND room (run coon chat create, then join demo-room)"];
        state.chat = true;
        return ["joined room demo-room as you", "* alice joined"];
      }
      return ["this mock does not cover that command (try help)"];
    }

    function stop() {
      timers.forEach(window.clearTimeout);
      timers = [];
      busy = false;
      input.readOnly = false;
    }

    function later(fn, ms) {
      if (instant) fn();
      else timers.push(window.setTimeout(fn, ms));
    }

    function run(line) {
      line = line.trim();
      if (!line || busy) return;
      history.push(line);
      cursor = history.length;
      input.value = "";
      suggest();
      if (line === "clear") { output.textContent = ""; return; }
      if (line === "reset") { start(); return; }
      print(prompt.textContent + " " + line, "cmd");
      var lines = execute(line);
      busy = true;
      input.readOnly = true;
      draw();
      later(function () {
        lines.forEach(function (text) {
          print(text, /^(conflict|error)|command not found/.test(text) ? "bad" : "out");
        });
        busy = false;
        input.readOnly = false;
        refresh();
      }, 320);
    }

    /* Chips type the command for you; Enter is still yours to press. */
    function type(text) {
      stop();
      input.value = "";
      input.focus();
      var i = 0;
      (function step() {
        if (instant) { input.value = text; suggest(); return; }
        input.value = text.slice(0, ++i);
        input.scrollLeft = input.scrollWidth;
        suggest();
        if (i < text.length) timers.push(window.setTimeout(step, 18));
      })();
    }

    function start() {
      stop();
      fresh();
      output.textContent = "";
      print("Mock shell, signed in to server \"work\". Type help, or press Tab then Enter.", "out");
      refresh();
    }

    form.addEventListener("submit", function (event) {
      event.preventDefault();
      run(input.value);
    });
    input.addEventListener("input", suggest);
    input.addEventListener("scroll", function () {
      ghost.style.transform = "translateX(" + -input.scrollLeft + "px)";
    });
    input.addEventListener("keydown", function (event) {
      var current = matches[picked];
      var open = current && current[0] !== input.value;
      var atEnd = input.selectionStart === input.value.length;
      var up = event.key === "ArrowUp";
      if ((event.key === "Tab" && !event.shiftKey && open) || (event.key === "ArrowRight" && atEnd && open)) {
        event.preventDefault();
        input.value = current[0];
        suggest();
      } else if (event.key === "Escape") {
        matches = [];
        draw();
      } else if (up || event.key === "ArrowDown") {
        event.preventDefault();
        if (input.value && !browsing && matches.length) {
          picked = (picked + (up ? matches.length - 1 : 1)) % matches.length;
          draw();
        } else if (up ? cursor > 0 : cursor < history.length) {
          cursor += up ? -1 : 1;
          input.value = history[cursor] || "";
          suggest();
          browsing = input.value !== "";
        }
      }
    });
    output.addEventListener("click", function () {
      if (!String(window.getSelection())) input.focus();
    });
    editor.addEventListener("input", function () {
      if (state.open === ".dev.vars") state.files[state.open] = editor.value;
    });
    teammate.addEventListener("click", function () {
      state.server.API_HOST = "teammate-" + (state.rev + 1) + ".example.com";
      state.rev += 1;
      print("* a teammate pushed rev " + state.rev + ". Now run coon push.", "out");
      refresh();
    });
    reset.addEventListener("click", start);
    chips.forEach(function (chip) {
      chip.addEventListener("click", function () {
        var name = chip.getAttribute("data-sample");
        var commands = {
          init: INIT,
          sync: "coon sync",
          push: "coon push",
          resolve: "coon resolve api --take local",
          chat: state.room ? "coon chat join demo-room" : "coon chat create"
        };
        type(commands[name]);
      });
    });

    root.classList.add("pg-live");
    start();
  }

  function setupTheme() {
    var button = document.querySelector(".theme-toggle");
    if (!button) return;
    var html = document.documentElement;
    var media = window.matchMedia("(prefers-color-scheme: dark)");
    function isDark() {
      var set = html.getAttribute("data-theme");
      return set ? set === "dark" : media.matches;
    }
    function label() { button.textContent = isDark() ? "Light mode" : "Dark mode"; }
    try {
      var saved = window.localStorage.getItem("coon-theme");
      if (saved === "light" || saved === "dark") html.setAttribute("data-theme", saved);
    } catch (error) { /* storage can be blocked */ }
    button.addEventListener("click", function () {
      var value = isDark() ? "light" : "dark";
      html.setAttribute("data-theme", value);
      try { window.localStorage.setItem("coon-theme", value); } catch (error) { /* ignore */ }
      label();
    });
    button.hidden = false;
    label();
  }

  function init() {
    setupTheme();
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
