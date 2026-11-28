package oauth

import (
	"fmt"
	"net/url"
)

// authorizeEndpoint is Google's OAuth 2.0 authorization endpoint.
const authorizeEndpoint = "https://accounts.google.com/o/oauth2/v2/auth"

// RedirectURI is the registered loopback callback for a port.
func RedirectURI(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d/callback", port)
}

// AuthURL builds the Google authorize URL for one login attempt. The browser
// goes straight to Google; the coon server is only contacted for the token
// exchange, so clientID and redirect_uri are all it needs.
func AuthURL(clientID string, port int, state string) string {
	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("redirect_uri", RedirectURI(port))
	q.Set("response_type", "code")
	q.Set("scope", "openid email profile")
	q.Set("state", state)
	return authorizeEndpoint + "?" + q.Encode()
}
