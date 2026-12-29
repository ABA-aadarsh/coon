import type { Child } from "hono/jsx";
import type { TUser } from "../types";
import { csrfField } from "./csrf";

/**
 * Server-rendered shell for the owner UI (plans/11-admin-ui.md): one inline
 * stylesheet, no client JS, nav, flash banner and the logout form. Every value
 * goes through hono/jsx escaping; nothing here bypasses it.
 */

/** Query params the action routes redirect back with (`?ok=` / `?error=`). */
export type TFlash = {
  readonly ok: string | null;
  readonly error: string | null;
};

/** Success flash keys -> messages. One place owns the wording. */
export const OK_MESSAGES: Readonly<Record<string, string>> = {
  slot_created: "Slot created.",
  slot_deleted: "Slot deleted.",
  slot_reset: "Slot reset — the next login rebinds it.",
  admin_created: "Admin promoted.",
  admin_removed: "Admin demoted.",
  project_created: "Project created.",
  project_deleted: "Project deleted.",
  app_created: "App created.",
  app_deleted: "App deleted.",
  env_created: "Environment created.",
  env_deleted: "Environment deleted.",
  scope_saved: "Scope saved.",
  scope_deleted: "Scope removed.",
  room_closed: "Room closed.",
};

/**
 * Error keys -> messages: the v1 codes from plans/01-standards.md plus the
 * UI-only `CSRF` key for a rejected form token. Unknown keys fall back to a
 * generic sentence — request input is never echoed.
 */
export const ERROR_MESSAGES: Readonly<Record<string, string>> = {
  UNAUTHORIZED: "session missing or expired — log in again",
  FORBIDDEN: "not permitted",
  SLOT_NOT_FOUND: "no slot for that account — create one first",
  ACCOUNT_MISMATCH: "account no longer matches its slot — reset the slot",
  VALIDATION: "check the values you entered",
  NOT_FOUND: "not found",
  CONFLICT: "that already exists",
  RATE_LIMITED: "too many attempts — wait a few minutes",
  OAUTH_FAILED: "github login failed",
  BAD_STATE: "login state is missing or expired",
  SERVER_ERROR: "something went wrong",
  CSRF: "form expired — reload the page and submit again",
};

const FLASH_FALLBACK_OK = "request completed";

const FLASH_FALLBACK_ERROR = "request failed";

/** Reads the flash params off the request URL the layout was rendered for. */
export function readFlash(url: string): TFlash {
  const params = new URL(url).searchParams;
  const ok = params.get("ok");
  const error = params.get("error");
  return {
    ok: ok === null || ok === "" ? null : ok,
    error: error === null || error === "" ? null : error,
  };
}

/** Resolves the banner text; `null` when the request carries no flash. */
export function flashMessage(
  flash: TFlash,
): { readonly kind: "ok" | "error"; readonly text: string } | null {
  if (flash.error !== null) {
    return { kind: "error", text: ERROR_MESSAGES[flash.error] ?? FLASH_FALLBACK_ERROR };
  }
  if (flash.ok !== null) {
    return { kind: "ok", text: OK_MESSAGES[flash.ok] ?? FLASH_FALLBACK_OK };
  }
  return null;
}

/** ISO-8601 UTC, second precision — stable and unambiguous in tables. */
export function formatTime(ms: number): string {
  return `${new Date(ms).toISOString().replace("T", " ").slice(0, 19)}Z`;
}

/**
 * How a user is named in the UI: email when the slot has one, otherwise the
 * GitHub login (a slot created from a login has no email until it is claimed).
 */
export function displayUser(user: {
  readonly email: string | null;
  readonly githubLogin: string | null;
}): string {
  return user.email ?? user.githubLogin ?? "—";
}

/**
 * Key for the JS-free two-step confirm state (`?confirm=slot:<id>`): the kind
 * prefix keeps ids from different tables from ever colliding in one page.
 */
export function confirmKey(kind: string, id: string): string {
  return `${kind}:${id}`;
}

const NAV_ITEMS: ReadonlyArray<{ readonly href: string; readonly label: string }> = [
  { href: "/admin", label: "dashboard" },
  { href: "/admin/slots", label: "slots" },
  { href: "/admin/admins", label: "admins" },
  { href: "/admin/projects", label: "projects" },
  { href: "/admin/scopes", label: "scopes" },
  { href: "/admin/chat", label: "chat" },
  { href: "/admin/audit", label: "audit" },
];

/**
 * Minimal, dark-mode-aware styling. Inline `<style>` is allowed by the admin
 * CSP (`style-src 'unsafe-inline'`); scripts are not.
 */
const STYLE = `
:root { color-scheme: light dark; }
* { box-sizing: border-box; }
body { margin: 0 auto; max-width: 72rem; padding: 0 1.25rem 3rem; line-height: 1.5;
  font-family: system-ui, -apple-system, "Segoe UI", sans-serif; }
header { display: flex; flex-wrap: wrap; align-items: baseline; gap: 1rem;
  padding: 1rem 0; border-bottom: 1px solid color-mix(in srgb, currentColor 25%, transparent); }
nav { display: flex; flex-wrap: wrap; gap: 1rem; }
nav a { text-decoration: none; border-bottom: 1px solid transparent; }
nav a:hover { border-bottom-color: currentColor; }
header .who { margin-left: auto; opacity: 0.75; font-size: 0.9rem; }
h1 { font-size: 1.35rem; margin: 1.25rem 0 0.5rem; }
h2 { font-size: 1.05rem; margin: 1.75rem 0 0.25rem; }
table { border-collapse: collapse; width: 100%; margin: 0.75rem 0; }
th, td { text-align: left; vertical-align: top; padding: 0.3rem 0.5rem;
  border-bottom: 1px solid color-mix(in srgb, currentColor 18%, transparent); font-size: 0.92rem; }
th { font-weight: 600; }
form { margin: 0.5rem 0; }
form.inline { display: inline; }
label { display: inline-block; margin-right: 0.5rem; }
input, select, button { font: inherit; padding: 0.2rem 0.35rem; }
button { cursor: pointer; }
fieldset { border: 1px solid color-mix(in srgb, currentColor 25%, transparent); margin: 0.5rem 0; }
.flash { margin: 1rem 0; padding: 0.45rem 0.8rem; border-radius: 4px; border: 1px solid; }
.flash.ok { border-color: #2f9e44; background: color-mix(in srgb, #2f9e44 15%, transparent); }
.flash.error { border-color: #e03131; background: color-mix(in srgb, #e03131 15%, transparent); }
.muted { opacity: 0.65; }
.badge { display: inline-block; padding: 0 0.4rem; border-radius: 3px; font-size: 0.8rem;
  border: 1px solid currentColor; opacity: 0.85; }
.danger { color: #e03131; }
pre { margin: 0; white-space: pre-wrap; word-break: break-word; font-size: 0.85rem; }
`;

type TLayoutProps = {
  readonly title: string;
  readonly children: Child;
  readonly user?: TUser;
  readonly csrf?: string;
  readonly flash?: TFlash;
};

/** Page shell: head, stylesheet, nav, flash banner, logout form, content. */
export function Layout(props: TLayoutProps) {
  const flash = props.flash === undefined ? null : flashMessage(props.flash);
  const chrome =
    props.user === undefined || props.csrf === undefined
      ? null
      : { user: props.user, csrf: props.csrf };

  return (
    <html lang="en">
      <head>
        <meta charset="utf-8" />
        <meta name="viewport" content="width=device-width, initial-scale=1" />
        <title>{`coon admin — ${props.title}`}</title>
        <style>{STYLE}</style>
      </head>
      <body>
        {chrome === null ? null : (
          <header>
            <nav>
              {NAV_ITEMS.map((item) => (
                <a href={item.href} key={item.href}>
                  {item.label}
                </a>
              ))}
            </nav>
            <span class="who">logged in as {displayUser(chrome.user)}</span>
            <form class="inline" method="post" action="/admin/logout">
              {csrfField(chrome.csrf)}
              <button type="submit">log out</button>
            </form>
          </header>
        )}
        {flash === null ? null : <div class={`flash ${flash.kind}`}>{flash.text}</div>}
        {props.children}
      </body>
    </html>
  );
}

/**
 * Standalone status page (403, login failure): no nav, no data, one sentence.
 * `message` is always a fixed server string, never request input.
 */
export function StatusPage(props: { readonly title: string; readonly message: string }) {
  return (
    <html lang="en">
      <head>
        <meta charset="utf-8" />
        <meta name="viewport" content="width=device-width, initial-scale=1" />
        <title>{`coon admin — ${props.title}`}</title>
        <style>{STYLE}</style>
      </head>
      <body>
        <h1>{props.title}</h1>
        <p>{props.message}</p>
      </body>
    </html>
  );
}
