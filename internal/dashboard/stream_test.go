package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"worker-telegram-backup/internal/backup"
)

func TestStreamRanges(t *testing.T) {
	h, root := setup(t)
	r := request(h, "POST", "/api/files?name=clip.MP4&channel=source", []byte("0123456789"))
	var f backup.File
	if r.Code != 201 || json.Unmarshal(r.Body.Bytes(), &f) != nil || len(f.Parts) != 3 {
		t.Fatal(r.Body.String())
	}
	url := "http://127.0.0.1:8896/api/files/" + f.ID + "/stream"
	for _, tc := range []struct {
		method, span     string
		code             int
		data, cr, length string
	}{
		{"GET", "", 200, "0123456789", "", "10"},
		{"HEAD", "", 200, "", "", "10"},
		{"GET", "bytes=0-0", 206, "0", "bytes 0-0/10", "1"},
		{"GET", "bytes=3-8", 206, "345678", "bytes 3-8/10", "6"},
		{"GET", "bytes=6-", 206, "6789", "bytes 6-9/10", "4"},
		{"GET", "bytes=-3", 206, "789", "bytes 7-9/10", "3"},
		{"GET", "bytes=8-999", 206, "89", "bytes 8-9/10", "2"},
		{"GET", "bytes=10-", 416, "", "bytes */10", ""},
		{"GET", "bytes=4-1", 416, "", "bytes */10", ""},
		{"GET", "bytes=-0", 416, "", "bytes */10", ""},
		{"GET", "bytes=bad", 416, "", "bytes */10", ""},
		{"GET", "bytes=0-1,5-6", 416, "", "bytes */10", ""},
	} {
		req := httptest.NewRequest(tc.method, url, http.NoBody)
		if tc.span != "" {
			req.Header.Set("Range", tc.span)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		got := w.Result()
		if got.StatusCode != tc.code || got.Header.Get("Content-Range") != tc.cr {
			t.Fatalf("%s %s: %v %v", tc.method, tc.span, got.Status, got.Header)
		}
		if tc.code != 416 && (got.Header.Get("Content-Length") != tc.length || got.Header.Get("Content-Type") != "video/mp4" || got.Header.Get("Accept-Ranges") != "bytes" || w.Body.String() != tc.data) {
			t.Fatalf("%s: %v %q", tc.span, got.Header, w.Body.String())
		}
	}
	// Missing earlier parts must not prevent a seek into the last part.
	if err := os.Remove(filepath.Join(root, "objects", "source", f.ID+".00001")); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", url, http.NoBody)
	req.Header.Set("Range", "bytes=8-9")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 206 || w.Body.String() != "89" {
		t.Fatal(w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", url, http.NoBody))
	if w.Code != 404 {
		t.Fatal("missing part", w.Code)
	}
	if paths, _ := filepath.Glob(filepath.Join(root, "restore-*")); len(paths) > 0 {
		t.Fatal(paths)
	}
	r = request(h, "POST", "/api/files?name=bad.html&channel=source", []byte("bad"))
	if json.Unmarshal(r.Body.Bytes(), &f) != nil {
		t.Fatal(r.Body.String())
	}
	if r = request(h, "GET", "/api/files/"+f.ID+"/stream", nil); r.Code != 415 {
		t.Fatal("unsupported inline format", r.Code)
	}
}

func TestPerUploadPartSize(t *testing.T) {
	h, _ := setup(t)
	target := "/api/files?name=a.mp4&channel=processed"
	r := request(h, "POST", target+"&partSizeMB=1", bytes.Repeat([]byte("a"), 1000001))
	var f backup.File
	if r.Code != 201 || json.Unmarshal(r.Body.Bytes(), &f) != nil || len(f.Parts) != 2 || f.Parts[0].Size != 1000000 || f.Parts[1].Size != 1 {
		t.Fatal("wrong decimal MB split", r.Code)
	}
	for _, size := range []string{"-1", "0", "1.2", "1901", "wat"} {
		if r = request(h, "POST", target+"&partSizeMB="+size, []byte("a")); r.Code != 400 {
			t.Fatal("invalid size accepted", size)
		}
	}
	r = request(h, "POST", target, []byte("ABCDE"))
	if r.Code != 201 || json.Unmarshal(r.Body.Bytes(), &f) != nil || len(f.Parts) != 2 || f.Parts[0].Size != 4 {
		t.Fatal("override changed defaults")
	}
}
