package dashboard

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"worker-telegram-backup/internal/backup"
)

// A downstream media reader may reuse a saved URL after a restart or a reindex.
func TestDirectStreamURL(t *testing.T) {
	h, root := setup(t)
	r := request(h, "POST", "/api/files?name=demo.mp4&channel=processed", []byte("0123456789"))
	var f backup.File
	if r.Code != 201 || json.Unmarshal(r.Body.Bytes(), &f) != nil {
		t.Fatal("upload failed")
	}
	path := "/api/files/" + f.ID
	if r = request(h, "POST", path+"/stream-link", nil); r.Code < 400 {
		t.Fatal("unexpected temporary stream link endpoint")
	}
	direct := path + "/stream"
	if r = request(h, "GET", direct, nil); r.Code != 200 || r.Body.String() != "0123456789" {
		t.Fatal("direct playback failed")
	}
	restored, err := backup.Open(filepath.Join(root, "new-index"), backup.Local{Root: filepath.Join(root, "objects")}, 8)
	if err != nil {
		t.Fatal(err)
	}
	if err = restored.Reindex(t.Context()); err != nil {
		t.Fatal(err)
	}
	fresh := New(restored, "local", 8, root, 3)
	defer fresh.Close()
	if r = request(fresh, "HEAD", direct, nil); r.Code != 200 || r.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatal("HEAD failed")
	}
	if r = request(fresh, "GET", direct, nil); r.Code != 200 || r.Body.String() != "0123456789" {
		t.Fatal("URL changed during recovery")
	}
	if r = request(fresh, "DELETE", path, nil); r.Code != 204 {
		t.Fatal("delete failed")
	}
	if r = request(fresh, "GET", direct, nil); r.Code != 404 {
		t.Fatal("URL must stop working after deletion")
	}
}
