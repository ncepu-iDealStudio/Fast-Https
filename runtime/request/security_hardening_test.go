package request

import (
	"strings"
	"testing"
)

// TestParseHeaderTransferEncodingAndContentLengthValidation 覆盖 S-01a：
// RFC 9112 §6.1/§6.3 请求帧头严格校验（多行 TE 合并、TE+CL 冲突、非法 TE、非法/冲突 CL）。
func TestParseHeaderTransferEncodingAndContentLengthValidation(t *testing.T) {
	rejectCases := []struct {
		name string
		raw  string
	}{
		{
			name: "multiline TE ending with identity",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Transfer-Encoding: chunked\r\nTransfer-Encoding: identity\r\n\r\n",
		},
		{
			name: "multiline TE with invalid coding before chunked",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Transfer-Encoding: invalid\r\nTransfer-Encoding: chunked\r\n\r\n",
		},
		{
			name: "multiline TE duplicate chunked",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Transfer-Encoding: chunked\r\nTransfer-Encoding: chunked\r\n\r\n",
		},
		{
			name: "single TE identity",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Transfer-Encoding: identity\r\n\r\n",
		},
		{
			name: "single TE chunked with parameter obfuscation",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Transfer-Encoding: chunked;q=0\r\n\r\n",
		},
		{
			name: "empty TE",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Transfer-Encoding: \r\n\r\n",
		},
		{
			name: "TE and CL together (CL first)",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Content-Length: 5\r\nTransfer-Encoding: chunked\r\n\r\n",
		},
		{
			name: "TE and CL together (TE first)",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Transfer-Encoding: chunked\r\nContent-Length: 5\r\n\r\n",
		},
		{
			name: "negative Content-Length",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Content-Length: -5\r\n\r\n",
		},
		{
			name: "plus-signed Content-Length",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Content-Length: +5\r\n\r\n",
		},
		{
			name: "non-numeric Content-Length",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Content-Length: 5abc\r\n\r\n",
		},
		{
			name: "comma-separated Content-Length",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Content-Length: 5, 5\r\n\r\n",
		},
		{
			name: "duplicate differing Content-Length",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Content-Length: 5\r\nContent-Length: 10\r\n\r\n",
		},
	}

	for _, tc := range rejectCases {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			req := RequestInit(false)
			if err := req.ParseHeader([]byte(tc.raw)); err != InvalidHeaders {
				t.Fatalf("ParseHeader() = %v, want InvalidHeaders", err)
			}
		})
	}

	acceptCases := []struct {
		name string
		raw  string
	}{
		{
			name: "single chunked TE",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Transfer-Encoding: chunked\r\n\r\n",
		},
		{
			name: "uppercase CHUNKED TE",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Transfer-Encoding: CHUNKED\r\n\r\n",
		},
		{
			name: "valid Content-Length zero",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Content-Length: 0\r\n\r\n",
		},
		{
			name: "duplicate identical Content-Length",
			raw: "POST /api HTTP/1.1\r\nHost: example.com\r\n" +
				"Content-Length: 5\r\nContent-Length: 5\r\n\r\n",
		},
	}

	for _, tc := range acceptCases {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			req := RequestInit(false)
			if err := req.ParseHeader([]byte(tc.raw)); err != RequestOk {
				t.Fatalf("ParseHeader() = %v, want RequestOk", err)
			}
		})
	}
}

// TestNormalizePathAbsoluteURIAndAsterisk 覆盖 S-06a：
// 绝对 URI 提取 path+query 后走同一规范化；非 http/https 与其他非法形式返回 false；
// asterisk-form "*" 仅允许 OPTIONS。
func TestNormalizePathAbsoluteURIAndAsterisk(t *testing.T) {
	cases := []struct {
		name   string
		target string
		want   string
		ok     bool
	}{
		{name: "http absolute uri normalized", target: "http://example.com/public/../admin?x=1", want: "/admin?x=1", ok: true},
		{name: "https absolute uri merge and decode", target: "https://example.com//a///b%2Fc?k=v", want: "/a/b/c?k=v", ok: true},
		{name: "http absolute uri without path", target: "http://example.com", want: "/", ok: true},
		{name: "http absolute uri with query only", target: "http://example.com?q=1", want: "/?q=1", ok: true},
		{name: "uppercase scheme absolute uri", target: "HTTP://Example.COM:8080/a/./b", want: "/a/b", ok: true},
		{name: "absolute uri double encoding rejected", target: "http://example.com/a%252fb", ok: false},
		{name: "absolute uri empty host rejected", target: "http:///a", ok: false},
		{name: "non-http scheme rejected", target: "ftp://example.com/a", ok: false},
		{name: "relative path rejected", target: "relative/path", ok: false},
		{name: "authority form rejected", target: "example.com:443", ok: false},
		{name: "asterisk with query rejected", target: "*?x=1", ok: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := NormalizePath(tc.target)
			if ok != tc.ok {
				t.Fatalf("NormalizePath(%q) ok = %v, want %v (got=%q)", tc.target, ok, tc.ok, got)
			}
			if ok && got != tc.want {
				t.Fatalf("NormalizePath(%q) = %q, want %q", tc.target, got, tc.want)
			}
		})
	}

	// asterisk-form "*" 仅允许 OPTIONS
	reqOpt := RequestInit(false)
	if err := reqOpt.ParseHeader([]byte("OPTIONS * HTTP/1.1\r\nHost: example.com\r\n\r\n")); err != RequestOk {
		t.Fatalf("OPTIONS * got %v, want RequestOk", err)
	}
	for _, method := range []string{"GET", "POST", "DELETE"} {
		req := RequestInit(false)
		if err := req.ParseHeader([]byte(method + " * HTTP/1.1\r\nHost: example.com\r\n\r\n")); err != PathInvalid {
			t.Fatalf("%s * got %v, want PathInvalid", method, err)
		}
	}
}

// TestParseHeaderMultipartMissingBoundaryRejected 覆盖 S-08a：
// 无 Content-Length 且 multipart/form-data 缺失 boundary 时必须返回 400（InvalidHeaders），
// RequestBodyValid 也不得返回 true。
func TestParseHeaderMultipartMissingBoundaryRejected(t *testing.T) {
	rejectCases := []string{
		"POST /upload HTTP/1.1\r\nHost: example.com\r\nContent-Type: multipart/form-data\r\n\r\n",
		"POST /upload HTTP/1.1\r\nHost: example.com\r\nContent-Type: multipart/form-data; boundary=\"\"\r\n\r\n",
		"POST /upload HTTP/1.1\r\nHost: example.com\r\nContent-Type: multipart/form-data; boundary=\r\n\r\n",
	}
	for _, raw := range rejectCases {
		req := RequestInit(false)
		if err := req.ParseHeader([]byte(raw)); err != InvalidHeaders {
			t.Fatalf("ParseHeader(%q) = %v, want InvalidHeaders", raw, err)
		}
	}

	// 直接调用 RequestBodyValid 的兜底保护
	manual := RequestInit(false)
	manual.Headers["Content-Type"] = "multipart/form-data"
	if manual.RequestBodyValid() {
		t.Fatal("RequestBodyValid() must return false when multipart boundary is missing and no Content-Length")
	}

	// 带 Content-Length 的 multipart 合法通过
	reqWithCL := RequestInit(false)
	if err := reqWithCL.ParseHeader([]byte("POST /upload HTTP/1.1\r\nHost: example.com\r\nContent-Type: multipart/form-data\r\nContent-Length: 5\r\n\r\nhello")); err != RequestOk {
		t.Fatalf("multipart with Content-Length got %v, want RequestOk", err)
	}

	// 无 Content-Length 但有合法 boundary 的 multipart 合法通过
	reqWithBoundary := RequestInit(false)
	if err := reqWithBoundary.ParseHeader([]byte("POST /upload HTTP/1.1\r\nHost: example.com\r\nContent-Type: multipart/form-data; boundary=abc123\r\n\r\n")); err != RequestOk {
		t.Fatalf("multipart with boundary got %v, want RequestOk", err)
	}
}

func TestRequestDuplicateHeadersAndMultipartOverlap(t *testing.T) {
	t.Run("duplicate Host rejected", func(t *testing.T) {
		req := RequestInit(false)
		raw := "GET / HTTP/1.1\r\nHost: a.example\r\nHost: b.example\r\n\r\n"
		if err := req.ParseHeader([]byte(raw)); err != InvalidHeaders {
			t.Fatalf("duplicate Host = %v, want InvalidHeaders", err)
		}
	})

	t.Run("multiple Cookie and Connection headers merged", func(t *testing.T) {
		req := RequestInit(false)
		raw := "GET / HTTP/1.1\r\nHost: a.example\r\nCookie: a=1\r\nCookie: b=2\r\nConnection: keep-alive\r\nConnection: close\r\n\r\n"
		if err := req.ParseHeader([]byte(raw)); err != RequestOk {
			t.Fatalf("ParseHeader = %v, want RequestOk", err)
		}
		if got := req.GetHeader("Cookie"); got != "a=1; b=2" {
			t.Fatalf("Cookie = %q, want %q", got, "a=1; b=2")
		}
		if req.IsKeepalive() {
			t.Fatal("merged Connection: keep-alive, close must not be keep-alive")
		}
	})

	t.Run("ByteRow encodes spaces and UTF-8; NormalizePath preserves %3F", func(t *testing.T) {
		req := RequestInit(false)
		if err := req.ParseHeader([]byte("GET /files/my%20doc%3Fv=1?q=2 HTTP/1.1\r\nHost: a.example\r\n\r\n")); err != RequestOk {
			t.Fatalf("ParseHeader = %v", err)
		}
		if req.Path != "/files/my doc%3Fv=1?q=2" {
			t.Fatalf("Path = %q, want %q", req.Path, "/files/my doc%3Fv=1?q=2")
		}
		wire := string(req.ByteRow())
		if !strings.HasPrefix(wire, "GET /files/my%20doc%3Fv=1?q=2 HTTP/1.1\r\n") {
			t.Fatalf("ByteRow request line = %q", wire)
		}
	})

	t.Run("multipart boundary split before final dash and trailing bytes truncated", func(t *testing.T) {
		req := RequestInit(false)
		req.Headers["Content-Type"] = "multipart/form-data; boundary=ABC"
		req.TryFixBody([]byte("--ABC\r\nbody\r\n--ABC-"))
		if req.RequestBodyValid() {
			t.Fatal("partial closing boundary must not complete")
		}
		req.TryFixBody([]byte("-\r\nGET /smuggled HTTP/1.1\r\n\r\n"))
		if !req.RequestBodyValid() {
			t.Fatal("closing boundary split across reads must be detected")
		}
		if strings.Contains(req.Body.String(), "smuggled") {
			t.Fatalf("trailing bytes after closing boundary leaked into body: %q", req.Body.String())
		}
	})
}
