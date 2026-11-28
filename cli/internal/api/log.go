package api

import (
	"encoding/json"
	"fmt"
)

// bodySummary describes a request body for verbose logging without ever
// printing its content. Environment values must not reach a log line, so a body
// carrying a "values" object is reduced to its key count and everything else is
// hidden outright (plans/07-cli-overview.md, plans/09-cli-auth.md).
func bodySummary(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(body, &probe); err == nil {
		if raw, ok := probe["values"]; ok {
			var values map[string]json.RawMessage
			if err := json.Unmarshal(raw, &values); err == nil {
				return fmt.Sprintf(`{"values":"<redacted %d keys>"}`, len(values))
			}
			return `{"values":"<redacted>"}`
		}
	}
	return "<redacted body>"
}
