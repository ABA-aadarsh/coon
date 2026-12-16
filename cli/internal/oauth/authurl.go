package oauth

import (
	"fmt"
	"net/url"
)

// authorizeEndpoint is GitHub's OAuth 2.0 authorization endpoint.
const authorizeEndpoint = "https://github.com/login/oauth/authorize"

// RedirectURI is the loopback callback for a port. GitHub ignores the port of a
// registered loopback URI, so any port works against one registered
// http://127.0.0.1/callback URL.
func RedirectURI(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d/callback", port)
}

// AuthURL builds the GitHub authorize URL for one login attempt. The browser
// goes straight to GitHub; the coon server is only contacted for the token
// exchange, so clientID, redirect_uri, state and the S256 PKCE challenge are all
// it needs.
func AuthURL(clientID string, port int, state, codeChallenge string) string {
	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("redirect_uri", RedirectURI(port))
	q.Set("scope", "read:user user:email")
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	return authorizeEndpoint + "?" + q.Encode()
}
