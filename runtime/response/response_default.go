package response

import (
	"fast-https/config"
	"fmt"
	"os"
	"strconv"
)

const (
	HTTP_SPLIT = "\r\n"
	FAST_HTTPS = "Server: Fast-Https"
)

const (
	HTTP_TEST         = "<h1 style='text-align:center;'>This is a test Page</h1>"
	HTTP_NOTFOUND     = "<h1 style='text-align:center;'>404 Not Found!</h1>"
	HTTP_SERVER_ERROR = "<h1 style='text-align:center;'>500 Server Error!</h1>"
	HTTP_TOO_MANY     = "<h1 style='text-align:center;'>403 too many!</h1>"
	HTTP_BLACK_BAN    = "<h1 style='text-align:center;'>403 Forbidden!</h1>"
)

func DefaultResponseBody(title, message string) string {
	body := `<html>
<head><title>%s</title></head>
<body>
<center><h1>%s</h1></center>
<hr><center>fast-https/%s</center>
</body>
</html>`
	return fmt.Sprintf(body, title, message, config.CURRENT_VERSION)
}

func DefaultTest() *Response {
	res := ResponseInit()
	res.SetFirstLine(200, "OK")
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", CachedDate())

	res.SetHeader("Content-Type", "text/html")
	body := []byte(DefaultResponseBody("Welcome to Fast-Https!", "Welcome to Fast-Https!"))
	res.SetHeader("Content-Length", strconv.Itoa(len(body)))
	res.SetBody(body)
	return res
}

// UseFile replaces the response body when path names a readable file.
// A missing or empty file leaves the original response in place.
func UseFile(res *Response, path string) {
	if res == nil || path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return
	}
	res.SetHeader("Content-Type", "text/html")
	res.SetHeader("Content-Length", strconv.Itoa(len(data)))
	res.SetBody(data)
}

func DefaultBadRequest() *Response {
	res := ResponseInit()
	res.SetFirstLine(400, "BADREQUEST")
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", CachedDate())

	res.SetHeader("Content-Type", "text/html")
	body := []byte(DefaultResponseBody("400 Bad Request", "The request could not be understood by the server due to malformed syntax."))
	res.SetHeader("Content-Length", strconv.Itoa(len(body)))
	res.SetBody(body)
	return res
}

// DefaultPayloadTooLarge 是 413：请求体超过 max_body_size。
//
// 必须真的回一个响应，而不是直接关连接——客户端（尤其是 curl、浏览器
// 上传、SDK）需要状态码才能区分「服务端拒绝」和「网络断了」。
func DefaultPayloadTooLarge() *Response {
	res := ResponseInit()
	res.SetFirstLine(413, "PAYLOADTOOLARGE")
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", CachedDate())

	res.SetHeader("Content-Type", "text/html")
	body := []byte(DefaultResponseBody("413 Payload Too Large",
		"The request body exceeds the size limit configured by the server."))
	res.SetHeader("Content-Length", strconv.Itoa(len(body)))
	res.SetBody(body)
	return res
}

// DefaultRequestHeaderFieldsTooLarge 是 431：请求头超过 max_header_size。
<<<<<<< HEAD
// 与 400 区分开，客户端才能看出是「头太长、改配置或精简 Cookie」，
// 而不是「请求语法写错了」。
=======
//
// 与 400 区分开：客户端据此知道该精简 Cookie / 头字段，而不是怀疑
// 请求语法写错了（RFC 7231 §6.5.11）。
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
func DefaultRequestHeaderFieldsTooLarge() *Response {
	res := ResponseInit()
	res.SetFirstLine(431, "REQUESTHEADERFIELDSTOOLARGE")
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", CachedDate())

	res.SetHeader("Content-Type", "text/html")
	body := []byte(DefaultResponseBody("431 Request Header Fields Too Large",
<<<<<<< HEAD
		"The request header fields exceed the size limit configured by the server."))
=======
		"The request header section exceeds the size limit configured by the server."))
	res.SetHeader("Content-Length", strconv.Itoa(len(body)))
	res.SetBody(body)
	return res
}

// DefaultExpectationFailed 是 417：Expect 头里的期望无法满足。
//
// 目前只支持 100-continue；其它期望按 RFC 7231 §5.1.1 回 417，
// 让客户端知道不是服务端读超时或请求语法错误。
func DefaultExpectationFailed() *Response {
	res := ResponseInit()
	res.SetFirstLine(417, "EXPECTATIONFAILED")
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", CachedDate())

	res.SetHeader("Content-Type", "text/html")
	body := []byte(DefaultResponseBody("417 Expectation Failed",
		"The expectation given in the Expect header cannot be met by this server."))
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
	res.SetHeader("Content-Length", strconv.Itoa(len(body)))
	res.SetBody(body)
	return res
}

func DefaultNotFound() *Response {
	res := ResponseInit()
	res.SetFirstLine(404, "NOTFOUND")
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", CachedDate())

	res.SetHeader("Content-Type", "text/html")
	body := []byte(DefaultResponseBody("404 Not Found", "The requested URL was not found on this server."))
	res.SetHeader("Content-Length", strconv.Itoa(len(body)))
	res.SetBody(body)
	return res
}

func DefaultTooMany() *Response {
	res := ResponseInit()
	res.SetFirstLine(429, "TOOMANY")
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", CachedDate())

	res.SetHeader("Content-Type", "text/html")
	body := []byte(DefaultResponseBody("429 Too Many Requests", "The request was rejected because the client has sent too many requests in a short period of time."))
	res.SetHeader("Content-Length", strconv.Itoa(len(body)))
	res.SetBody(body)
	return res
}

func DefaultServerError() *Response {
	res := ResponseInit()
	res.SetFirstLine(500, "SERVERERROR")
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", CachedDate())

	res.SetHeader("Content-Type", "text/html")
	body := []byte(DefaultResponseBody("500 Server Error", "The server encountered an internal error and was unable to complete your request."))
	res.SetHeader("Content-Length", strconv.Itoa(len(body)))
	res.SetBody(body)
	return res
}

func DefaultBadGateway() *Response {
	res := ResponseInit()
	res.SetFirstLine(502, "BADGATEWAY")
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", CachedDate())

	res.SetHeader("Content-Type", "text/html")
	body := []byte(DefaultResponseBody("502 Bad Gateway", "The upstream server returned an invalid or oversized response."))
	res.SetHeader("Content-Length", strconv.Itoa(len(body)))
	res.SetBody(body)
	return res
}

func DefaultServerHeaderError() *Response {
	res := ResponseInit()
	res.SetFirstLine(500, "SERVERHeaderERROR")
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", CachedDate())

	res.SetHeader("Content-Type", "text/html")
	body := []byte(DefaultResponseBody("500 Server Error", "The server encountered an proxy header error"))
	res.SetHeader("Content-Length", strconv.Itoa(len(body)))
	res.SetBody(body)
	return res
}

func DefaultForbidden() *Response {
	res := ResponseInit()
	res.SetFirstLine(403, "FORBIDDEN")
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", CachedDate())

	res.SetHeader("Content-Type", "text/html")
	body := []byte(DefaultResponseBody("403 Forbidden", "The request was rejected by the application firewall."))
	res.SetHeader("Content-Length", strconv.Itoa(len(body)))
	res.SetBody(body)
	return res
}

func DefaultBlackBan() *Response {
	res := ResponseInit()
	res.SetFirstLine(403, "FORBIDDEN")
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", CachedDate())

	res.SetHeader("Content-Type", "text/html")
	body := []byte(DefaultResponseBody("403 Forbidden", "The request was rejected because the client has been blacklisted."))
	res.SetHeader("Content-Length", strconv.Itoa(len(body)))
	res.SetBody(body)
	return res
}
