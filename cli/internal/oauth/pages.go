package oauth

import (
	"fmt"
	"html"
	"net/http"
)

// pageShell is the shared minimal page: no JavaScript, no external assets.
const pageShell = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>%s — coon</title>
<style>
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;font:16px/1.5 system-ui,sans-serif;background:#0f1115;color:#e8e8e8}
main{max-width:32rem;margin:1rem;padding:2rem;border:1px solid #2a2f3a;border-radius:12px;background:#161a21}
h1{margin:0 0 .5rem;font-size:1.25rem;font-weight:600}
p{margin:0;color:#a9b0bd}
</style>
</head>
<body><main>%s</main></body>
</html>
`

// SuccessPage is the page shown once the authorization code is captured.
func SuccessPage() []byte {
	return renderPage("Login complete",
		`<h1>Login complete</h1><p>Login complete. You can close this window and return to your terminal.</p>`)
}

// StateMismatchPage is the page shown when the callback state does not match
// the login that is in flight.
func StateMismatchPage() []byte {
	return renderPage("Login failed",
		`<h1>Login failed</h1><p>state mismatch, abort login</p>`)
}

// NotFoundPage is the page shown for any request that is not /callback.
func NotFoundPage() []byte {
	return renderPage("Not found",
		`<h1>Not found</h1><p>not found — the login callback lives at /callback</p>`)
}

// ErrorPage is a generic failure page with a fixed, non-user-supplied message.
func ErrorPage(message string) []byte {
	return renderPage("Login failed",
		`<h1>Login failed</h1><p>`+html.EscapeString(message)+`</p>`)
}

// renderPage joins the shell with its title and body.
func renderPage(title, body string) []byte {
	return []byte(fmt.Sprintf(pageShell, title, body))
}

// writePage writes an HTML page with no-store caching: the callback page must
// not be cached or replayed.
func writePage(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
