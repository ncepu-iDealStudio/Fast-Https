package appfirewall

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/guardianwaf/guardianwaf"
)

// Only reconsider the two known body heuristics together. Unknown findings,
// scoring changes and non-body signals must retain the original decision.
func documentData(r *http.Request, body []byte, result guardianwaf.Result) []byte {
	if result.TotalScore != 140 || len(result.Findings) != 2 || r.Method != "POST" || len(body) > 4096 || r.ContentLength != int64(len(body)) {
		return nil
	}
	var script, redirect bool
	for _, f := range result.Findings {
		if f.Location != "body" {
			return nil
		}
		switch f.Detector {
		case "xss":
			script = f.Score == 95 && f.Description == "Script block detected: <script>...</script>"
		case "cmdi":
			redirect = f.Score == 45 && f.Description == "Output redirection operator detected"
		}
	}
	if !script || !redirect {
		return nil
	}
	var contentType string
	for key, values := range r.Header {
		switch {
		case strings.EqualFold(key, "Content-Type"):
			if contentType != "" || len(values) != 1 || values[0] == "" {
				return nil
			}
			contentType = values[0]
		case strings.EqualFold(key, "Content-Encoding"), strings.EqualFold(key, "Content-Disposition"):
			return nil
		}
	}
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil || mt != "text/plain" || len(params) > 1 || len(params) == 1 && !strings.EqualFold(params["charset"], "utf-8") {
		return nil
	}
	// This is a complete plain-text document, not an HTML fragment. Require a
	// canonical data wrapper and an intentionally small, unescaped JSON alphabet.
	const start = `<script type="application/json">`
	const end = "</script>"
	if !bytes.HasPrefix(body, []byte(start)) || !bytes.HasSuffix(body, []byte(end)) {
		return nil
	}
	data := body[len(start) : len(body)-len(end)]
	if len(data) < 2 || data[0] != '{' || data[len(data)-1] != '}' {
		return nil
	}
	for _, c := range data {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(`{}[]":, _`, rune(c)) {
			continue
		}
		return nil
	}
	if !json.Valid(data) {
		return nil
	}
	return data
}

// Run the same policy again on the data, leaving headers, URL and original
// business bytes intact. Do not suppress any residual finding.
func cleanDocument(eng *guardianwaf.Engine, r *http.Request, body []byte, result guardianwaf.Result) bool {
	data := documentData(r, body, result)
	if data == nil {
		return false
	}
	check := r.Clone(r.Context())
	check.Body = io.NopCloser(bytes.NewReader(data))
	check.ContentLength = int64(len(data))
	check.Header.Del("Content-Length")
	next := eng.Check(check)
	return next.Action == "pass" && !next.Blocked && !next.Logged && next.TotalScore == 0 && len(next.Findings) == 0 && next.RequestID != ""
}
