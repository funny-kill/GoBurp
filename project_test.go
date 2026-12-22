package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestProjectExportImportRoundTrip(t *testing.T) {
	src := NewStore(800)
	rawReq := []byte("GET /a HTTP/1.1\r\nHost: example.com\r\n\r\n")
	rawResp := append([]byte("HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\n"), 0x00, 0x01, 0xff)
	body := []byte("hi")
	src.Add(&HistEntry{
		Time: "10:00:00", Source: "proxy", Method: "GET", URL: "http://example.com/a",
		Host: "example.com", Scheme: "http", Status: 200, Mime: "text/plain",
		Length: 2, Duration: 12, Note: "first", ReqRaw: rawReq, RespRaw: rawResp, RespBody: body,
	})
	src.Add(&HistEntry{
		Time: "10:00:01", Source: "repeater", Method: "POST", URL: "https://example.com/b",
		Host: "example.com", Scheme: "https", Status: 404, Mime: "application/json",
		Length: 0, Duration: 30, Note: "", ReqRaw: []byte("POST /b HTTP/1.1\r\nHost: example.com\r\n\r\n"),
	})

	pf := src.ExportProject()
	if pf.Format != projectFormat || pf.Version != projectVersion || pf.Count != 2 || len(pf.History) != 2 {
		t.Fatalf("unexpected project file meta: %+v", pf)
	}
	if pf.History[0].URL != "http://example.com/a" || pf.History[1].URL != "https://example.com/b" {
		t.Fatalf("export should keep chronological order: %+v", pf.History)
	}

	raw, err := json.Marshal(pf)
	if err != nil {
		t.Fatal(err)
	}
	var parsed ProjectFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}

	dst := NewStore(800)
	added, skipped := dst.ImportProject(parsed.History)
	if added != 2 || skipped != 0 || dst.Count() != 2 {
		t.Fatalf("import mismatch: added=%d skipped=%d count=%d", added, skipped, dst.Count())
	}
	e1 := dst.Get(1)
	if e1 == nil || e1.URL != "http://example.com/a" || e1.Note != "first" || e1.Duration != 12 || e1.Source != "proxy" {
		t.Fatalf("imported meta mismatch: %+v", e1)
	}
	if !bytes.Equal(e1.ReqRaw, rawReq) || !bytes.Equal(e1.RespRaw, rawResp) || !bytes.Equal(e1.RespBody, body) {
		t.Fatalf("imported raw bytes mismatch")
	}
	e2 := dst.Get(2)
	if e2 == nil || e2.Method != "POST" || e2.Status != 404 {
		t.Fatalf("imported second entry mismatch: %+v", e2)
	}

	// 同一份项目再导一次：全部按重复跳过
	added, skipped = dst.ImportProject(parsed.History)
	if added != 0 || skipped != 2 || dst.Count() != 2 {
		t.Fatalf("dedupe failed: added=%d skipped=%d count=%d", added, skipped, dst.Count())
	}

	// 非法条目：坏 base64 / 缺 method 与 url 跳过，有效条目仍可导入
	added, skipped = dst.ImportProject([]ProjectEntry{
		{Method: "GET", URL: "http://x/", ReqB64: "!!!not-base64!!!"},
		{Method: "GET", ReqB64: ""},
		{Source: "", Time: "11:00:00", Method: "GET", URL: "http://example.com/new", Status: 200},
	})
	if added != 1 || skipped != 2 || dst.Count() != 3 {
		t.Fatalf("mixed import mismatch: added=%d skipped=%d count=%d", added, skipped, dst.Count())
	}
	if e := dst.Get(3); e == nil || e.Source != "import" || e.URL != "http://example.com/new" {
		t.Fatalf("default source mismatch: %+v", e)
	}
}

func TestProjectImportRespectsStoreMax(t *testing.T) {
	s := NewStore(2)
	entries := []ProjectEntry{
		{Time: "1", Method: "GET", URL: "http://x/1"},
		{Time: "2", Method: "GET", URL: "http://x/2"},
		{Time: "3", Method: "GET", URL: "http://x/3"},
	}
	added, skipped := s.ImportProject(entries)
	if added != 3 || skipped != 0 || s.Count() != 2 {
		t.Fatalf("max cap mismatch: added=%d skipped=%d count=%d", added, skipped, s.Count())
	}
	list := s.List()
	if list[0].URL != "http://x/3" || list[1].URL != "http://x/2" {
		t.Fatalf("unexpected retained entries: %+v", list)
	}
}
