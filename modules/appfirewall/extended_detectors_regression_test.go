package appfirewall

import (
	"testing"

	"fast-https/config"
	"fast-https/runtime/listener"
)

// TestRemainingTenDetectorsRegression 针对除首批三类（sqli/xss/cmdi）外的其余 10 类检测器：
// nosqli、ssti、ldapi、lfi、xxe、ssrf、openredirect、smuggling、crlf、graphql，
// 逐一验证单检测器隔离命中、三模式（disabled/monitor/enforce）与 H1/H2 一致性及正常业务零误报。
func TestRemainingTenDetectorsRegression(t *testing.T) {
	type benignSpec struct {
		name        string
		method      string
		uri         string
		contentType string
		body        string
	}
	type detSpec struct {
		detector    string
		cwe         string
		fixtureName string
		method      string
		uri         string
		contentType string
		body        string
		extraHeader map[string]string
		benign      benignSpec
	}

	specs := []detSpec{
		{
			detector:    "nosqli",
			cwe:         "CWE-943",
			fixtureName: "mongo_ne_operator_json",
			method:      "POST",
			uri:         "/api/login",
			contentType: "application/json",
			body:        `{"username":"admin","password":{"$ne":""}}`,
			benign: benignSpec{
				name:        "normal_json_price_filter",
				method:      "POST",
				uri:         "/api/items",
				contentType: "application/json",
				body:        `{"category":"books","currency":"CNY","minPrice":20}`,
			},
		},
		{
			detector:    "ssti",
			cwe:         "CWE-1336",
			fixtureName: "jinja_template_expr",
			method:      "POST",
			uri:         "/api/render",
			contentType: "application/json",
			body:        `{"template":"{{7*7}} {{config.items()}}"}`,
			benign: benignSpec{
				name:        "normal_markdown_doc",
				method:      "POST",
				uri:         "/api/render",
				contentType: "text/plain; charset=utf-8",
				body:        "Project summary: version 9.0 released on 2026-12-31.",
			},
		},
		{
			detector:    "ldapi",
			cwe:         "CWE-90",
			fixtureName: "ldap_wildcard_filter",
			method:      "GET",
			uri:         "/api/directory?user=*)(uid=*))(|(uid=*",
			benign: benignSpec{
				name:   "normal_directory_lookup",
				method: "GET",
				uri:    "/api/directory?user=maxichen&dept=security",
			},
		},
		{
			detector:    "lfi",
			cwe:         "CWE-22",
			fixtureName: "dotdot_passwd_traversal",
			method:      "GET",
			uri:         "/api/download?file=../../../../etc/passwd",
			benign: benignSpec{
				name:   "normal_download_filename",
				method: "GET",
				uri:    "/api/download?file=manual-v9.pdf",
			},
		},
		{
			detector:    "xxe",
			cwe:         "CWE-611",
			fixtureName: "xml_external_entity_doctype",
			method:      "POST",
			uri:         "/api/xml",
			contentType: "application/xml",
			body:        `<?xml version="1.0"?><!DOCTYPE foo [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><root>&xxe;</root>`,
			benign: benignSpec{
				name:        "normal_plain_xml",
				method:      "POST",
				uri:         "/api/xml",
				contentType: "application/xml",
				body:        `<?xml version="1.0"?><note><to>QA</to><body>Ready</body></note>`,
			},
		},
		{
			detector:    "ssrf",
			cwe:         "CWE-918",
			fixtureName: "cloud_metadata_url",
			method:      "GET",
			uri:         "/api/fetch?url=http://169.254.169.254/latest/meta-data/",
			benign: benignSpec{
				name:   "normal_public_doc_ref",
				method: "GET",
				uri:    "/api/fetch?topic=http-status-codes&lang=zh",
			},
		},
		{
			detector:    "openredirect",
			cwe:         "CWE-601",
			fixtureName: "external_next_redirect",
			method:      "GET",
			uri:         "/login?next=https://evil.example.invalid/phish",
			benign: benignSpec{
				name:   "normal_relative_next_path",
				method: "GET",
				uri:    "/login?next=/dashboard/overview",
			},
		},
		{
			detector:    "smuggling",
			cwe:         "CWE-444",
			fixtureName: "te_cl_conflict_header",
			method:      "POST",
			uri:         "/api/submit",
			contentType: "text/plain",
			body:        "0\r\n\r\n",
			extraHeader: map[string]string{
				"Transfer-Encoding": "chunked",
				"Content-Length":    "5",
			},
			benign: benignSpec{
				name:        "normal_post_submit",
				method:      "POST",
				uri:         "/api/submit",
				contentType: "application/json",
				body:        `{"status":"ok"}`,
			},
		},
		{
			detector:    "crlf",
			cwe:         "CWE-113",
			fixtureName: "encoded_crlf_set_cookie",
			method:      "GET",
			uri:         "/api/redirect?lang=en%0d%0aSet-Cookie:%20session=hijack",
			benign: benignSpec{
				name:   "normal_lang_query",
				method: "GET",
				uri:    "/api/redirect?lang=zh-CN",
			},
		},
		{
			detector:    "graphql",
			cwe:         "CWE-400",
			fixtureName: "deep_nested_introspection",
			method:      "POST",
			uri:         "/graphql",
			contentType: "application/json",
			body:        `{"query":"{ __schema { types { name fields { name type { name ofType { name ofType { name ofType { name } } } } } } } }"}`,
			benign: benignSpec{
				name:        "normal_graphql_item_query",
				method:      "POST",
				uri:         "/graphql",
				contentType: "application/json",
				body:        `{"query":"query { project(id: \"1\") { id name } }"}`,
			},
		},
	}

	for _, sp := range specs {
		sp := sp
		t.Run(sp.detector+"_"+sp.cwe, func(t *testing.T) {
			t.Cleanup(ShutdownWAF)
			ResetStatsForTest()

			rules := []string{sp.detector}
			loc := &listener.ListenCfg{AppFireWall: rules}

			// 1. 单检测器隔离检查：核实检测器注册生效，记录真实 score、blocked 与 findings 归属
			if err := BuildWAF(cfgWith(rules, &config.WAFConfig{
				Mode:           "enforce",
				BlockThreshold: 50,
				LogThreshold:   25,
			})); err != nil {
				t.Fatalf("BuildWAF(%s): %v", sp.detector, err)
			}
			st := current.Load()
			if st == nil {
				t.Fatalf("expected active state for %s", sp.detector)
			}
			eng := st.engineFor(loc)
			if eng == nil {
				t.Fatalf("expected isolated engine for %s", sp.detector)
			}

			ev := testEvent(sp.method, sp.uri, sp.body)
			if sp.contentType != "" {
				ev.RR.Req.Headers["Content-Type"] = sp.contentType
			}
			for k, v := range sp.extraHeader {
				ev.RR.Req.Headers[k] = v
			}
			res := eng.Check(toHTTPRequest(ev))
			dets := uniqueDetectors(res.Findings)
			if !containsString(dets, sp.detector) {
				t.Fatalf("isolated detector=%s fixture=%s did not attribute to %s (score=%d blocked=%v detectors=%v)",
					sp.detector, sp.fixtureName, sp.detector, res.TotalScore, res.Blocked, dets)
			}
			t.Logf("isolated category=%s cwe=%s fixture=%s score=%d blocked=%v action=%s detectors=%v",
				sp.detector, sp.cwe, sp.fixtureName, res.TotalScore, res.Blocked, res.Action, dets)

			// 2. 三模式 + H1/H2 裁决一致性 + 正常业务零误报
			for _, mode := range []string{"disabled", "monitor", "enforce"} {
				if err := BuildWAF(cfgWith(rules, &config.WAFConfig{
					Mode:           mode,
					BlockThreshold: 50,
					LogThreshold:   25,
				})); err != nil {
					t.Fatalf("BuildWAF(%s/%s): %v", sp.detector, mode, err)
				}
				for _, h2 := range []bool{false, true} {
					posEv := testEvent(sp.method, sp.uri, sp.body)
					posEv.RR.Req.H2 = h2
					if sp.contentType != "" {
						posEv.RR.Req.Headers["Content-Type"] = sp.contentType
					}
					for k, v := range sp.extraHeader {
						posEv.RR.Req.Headers[k] = v
					}
					gotPos := Allowed(loc, posEv)
					wantPos := true
					if mode == "enforce" && res.Blocked {
						wantPos = false
					}
					if gotPos != wantPos {
						t.Fatalf("category=%s mode=%s h2=%v allowed=%v want=%v (score=%d)",
							sp.detector, mode, h2, gotPos, wantPos, res.TotalScore)
					}
					if posEv.RR.Req.Body.String() != sp.body {
						t.Fatalf("category=%s WAF mutated positive request body", sp.detector)
					}

					// 正常业务对照必须零误报且正文 SHA-256 不变
					bEv := testEvent(sp.benign.method, sp.benign.uri, sp.benign.body)
					bEv.RR.Req.H2 = h2
					if sp.benign.contentType != "" {
						bEv.RR.Req.Headers["Content-Type"] = sp.benign.contentType
					}
					wantHash := sha256Hex([]byte(sp.benign.body))
					if !Allowed(loc, bEv) {
						t.Fatalf("FALSE POSITIVE: category=%s mode=%s h2=%v benign=%s blocked",
							sp.detector, mode, h2, sp.benign.name)
					}
					if sha256Hex(bEv.RR.Req.Body.Bytes()) != wantHash {
						t.Fatalf("category=%s benign=%s body mutated", sp.detector, sp.benign.name)
					}
				}
			}
		})
	}
}
