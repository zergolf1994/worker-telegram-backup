// Package backup manages one manifest per backup. Message IDs are scoped to a channel.
package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxParts    = 10000
	MaxManifest = 4 << 20
)

var (
	ErrInvalid   = errors.New("invalid file or channel")
	ErrBusy      = errors.New("backup is busy")
	ErrIntegrity = errors.New("backup is incomplete or damaged")
	validID      = regexp.MustCompile("^[a-f0-9]{32}$")
)

type Store interface {
	// SharedChannel reports whether both categories use one physical destination.
	SharedChannel() bool
	// DocumentSizes returns sizes in request order and -1 for missing or mismatched documents.
	DocumentSizes(ctx context.Context, channel string, refs []DocumentRef) ([]int64, error)
	Put(ctx context.Context, channel, key, name string, size int64, data io.Reader) (Receipt, error)
	Get(ctx context.Context, channel, key string, id int64, dst io.Writer) error
	GetRange(ctx context.Context, channel, key string, id, offset, length int64, dst io.Writer) error
	Delete(ctx context.Context, channel, key string, id int64) error
	Manifests(ctx context.Context, visit func(channel, key string, id int64) error) error
}

type Part struct {
	DCID      int    `json:"dcId,omitempty"`
	MessageID int64  `json:"messageId"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
}

type File struct {
	UploadDC        int       `json:"uploadDC,omitempty"` // Requested upload route. Only Part.DCID describes the saved document.
	UploadMediaOnly bool      `json:"uploadMediaOnly,omitempty"`
	UploaderID      int64     `json:"uploaderId,omitempty"`
	UploaderName    string    `json:"uploaderName,omitempty"`
	DCCheckedAt     string    `json:"dcCheckedAt,omitempty"`
	ID              string    `json:"id"`
	Channel         string    `json:"channel"`
	Name            string    `json:"name"`
	Size            int64     `json:"size"`
	SHA256          string    `json:"sha256"`
	Created         time.Time `json:"created"`
	Parts           []Part    `json:"parts"`
	State           string    `json:"state"`
	ManifestID      int64     `json:"manifestId,omitempty"`
}

func (f File) PartName(number int) string {
	if number == 0 || len(f.Parts) == 1 {
		return f.Name
	}
	return fmt.Sprintf("%s.%03d", f.Name, number)
}

func partKey(id string, n int) string { return fmt.Sprintf("%s.%05d", id, n) }
func manifestKey(id string) string    { return id + ".json" }

func validInput(channel, name string, size int64) bool {
	return (channel == "source" || channel == "processed") && size > 0 &&
		name != "" && name != "." && name != ".." && len(name) <= 240 && utf8.ValidString(name) &&
		!strings.ContainsAny(name, "/\\:") && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (f File) validate() error {
	if !(UploadTarget{DC: f.UploadDC, MediaOnly: f.UploadMediaOnly}).Valid() {
		return ErrInvalid
	}
	if !validID.MatchString(f.ID) || !validInput(f.Channel, f.Name, f.Size) || len(f.Parts) > MaxParts {
		return ErrInvalid
	}
	if f.State != "ready" && f.State != "incomplete" && f.State != "deleting" {
		return ErrInvalid
	}
	var total int64
	for _, part := range f.Parts {
		if part.MessageID <= 0 || part.Size <= 0 || part.Size > f.Size-total || len(part.SHA256) != 64 {
			return ErrIntegrity
		}
		total += part.Size
	}
	if f.State == "ready" && (total != f.Size || len(f.SHA256) != 64) {
		return ErrIntegrity
	}
	return nil
}

type Service struct {
	index     *sqliteIndex
	dir       string
	store     Store
	partSize  int64
	mu        sync.Mutex
	dcCheck   sync.Mutex
	benchmark sync.Mutex
	files     map[string]File
	busy      map[string]bool
	readers   map[string]int
}

func Open(dir string, store Store, partSize int64) (*Service, error) {
	if partSize <= 0 {
		return nil, ErrInvalid
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := &Service{dir: dir, store: store, partSize: partSize, files: make(map[string]File), busy: make(map[string]bool), readers: make(map[string]int)}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var file File
		if json.Unmarshal(data, &file) != nil || file.validate() != nil || manifestKey(file.ID) != entry.Name() {
			return nil, fmt.Errorf("invalid manifest %s", entry.Name())
		}
		s.files[file.ID] = file
	}
	return s, nil
}

func (s *Service) save(f File) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if s.index != nil {
		err = s.index.put(f, data)
	} else {
		err = writeAtomic(filepath.Join(s.dir, manifestKey(f.ID)), bytes.NewReader(data), int64(len(data)))
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.files[f.ID] = f
	s.mu.Unlock()
	return nil
}

func (s *Service) SharedChannel() bool { return s.store.SharedChannel() }

func (s *Service) List() []File {
	s.mu.Lock()
	defer s.mu.Unlock()
	files := make([]File, 0, len(s.files))
	for _, file := range s.files {
		if file.State == "incomplete" && s.busy[file.ID] {
			file.State = "uploading"
		}
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Created.After(files[j].Created) })
	return files
}

func (s *Service) Find(id string) (File, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	file, ok := s.files[id]
	return file, ok
}

func (s *Service) claim(id string) (File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.files[id]
	if !ok {
		return File{}, fs.ErrNotExist
	}
	if s.busy[id] || s.readers[id] != 0 {
		return File{}, ErrBusy
	}
	s.busy[id] = true
	return f, nil
}

func (s *Service) release(id string) {
	s.mu.Lock()
	delete(s.busy, id)
	s.mu.Unlock()
}

// Upload consumes at most one part at a time. Every acknowledged message is
// journaled before continuing, so an interrupted upload can be cleaned up.
func (s *Service) Upload(ctx context.Context, channel, name string, size int64, src io.Reader) (File, error) {
	return s.UploadWithPartSize(ctx, channel, name, size, s.partSize, src)
}

// UploadWithPartSize keeps the per-request setting independent of concurrent uploads.
func (s *Service) UploadWithPartSize(ctx context.Context, channel, name string, size, partSize int64, src io.Reader) (File, error) {
	return s.UploadToDC(ctx, channel, name, size, partSize, UploadTarget{}, src)
}

// UploadToDC binds a single account and target to the file, including its manifest.
// Zero keeps the normal uploader. An explicit choice must never fall back to it.
func (s *Service) UploadToDC(ctx context.Context, channel, name string, size, partSize int64, target UploadTarget, src io.Reader) (File, error) {
	if !validInput(channel, name, size) || partSize < 1 || partSize > 1900<<20 || (size-1)/partSize >= MaxParts {
		return File{}, ErrInvalid
	}
	if !s.ValidUploadDC(target) {
		return File{}, ErrInvalid
	}
	var err error
	var release func()
	if target.DC == 0 {
		ctx, err = s.begin(ctx, UploadJob)
	} else {
		// The route must see the DC before pinning the uploader.
		ctx, release, err = s.store.(uploadDCProvider).BeginUploadDC(ctx, target)
	}
	if err != nil {
		return File{}, err
	}
	if release != nil {
		defer release()
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return File{}, err
	}
	f := File{
		ID: hex.EncodeToString(nonce[:]), Channel: channel, Name: name, Size: size,
		Created: time.Now().UTC(), State: "incomplete", Parts: []Part{},
		UploadDC: target.DC, UploadMediaOnly: target.MediaOnly,
	}
	if a, ok := ctx.Value(uploaderKey{}).(uploader); ok {
		f.UploaderID = a.id
		f.UploaderName = a.name
	}
	s.mu.Lock()
	s.busy[f.ID] = true
	s.mu.Unlock()
	defer s.release(f.ID)
	if err := s.save(f); err != nil {
		return File{}, err
	}
	if err := s.send(ctx, &f, partSize, src); err != nil {
		// The browser may disconnect. Cleanup needs an independent context.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer cancel()
		if cleanupErr := s.remove(cleanup, f); cleanupErr != nil {
			log.Printf("cleanup pending %s: %v", f.ID, cleanupErr)
		}
		return File{}, err
	}
	return f, nil
}

func (s *Service) send(ctx context.Context, f *File, partSize int64, src io.Reader) error {
	whole := sha256.New()
	count := int((f.Size-1)/partSize + 1)
	width, threads, dir := 1, 1, ""
	st, ok := s.store.(partStager)
	if ok && count > 1 {
		width, threads, dir = st.UploadPlan(count)
	}
	if width > 1 {
		if err := s.sendParallel(ctx, f, partSize, src, whole, st, width, threads, dir); err != nil {
			return err
		}
	} else if err := s.sendSerial(ctx, f, partSize, src, whole); err != nil {
		return err
	}
	return s.finishUpload(ctx, f, hex.EncodeToString(whole.Sum(nil)))
}

func (s *Service) sendSerial(ctx context.Context, f *File, partSize int64, src io.Reader, whole io.Writer) error {
	for remaining := f.Size; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		length := min(remaining, partSize)
		n := len(f.Parts) + 1
		name := f.Name
		if f.Size > partSize {
			name = fmt.Sprintf("%s.%03d", name, n)
		}
		piece := sha256.New()
		r := &io.LimitedReader{R: src, N: length}
		data := io.TeeReader(r, io.MultiWriter(whole, piece))
		receipt, err := s.store.Put(ctx, f.Channel, partKey(f.ID, n), name, length, data)
		if err != nil {
			return fmt.Errorf("upload part %d: %w", n, err)
		}
		f.Parts = append(f.Parts, Part{MessageID: receipt.MessageID, DCID: receipt.DCID, Size: length, SHA256: hex.EncodeToString(piece.Sum(nil))})
		if r.N != 0 {
			return io.ErrUnexpectedEOF
		}
		if err = s.save(*f); err != nil {
			return err
		}
		remaining -= length
	}
	return nil
}

func (s *Service) finishUpload(ctx context.Context, f *File, checksum string) error {
	f.SHA256 = checksum
	f.State = "ready"
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	key := manifestKey(f.ID)
	receipt, err := s.store.Put(ctx, f.Channel, key, key, int64(len(data)), bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("save manifest: %w", err)
	}
	f.ManifestID = receipt.MessageID
	return s.save(*f)
}

// Restore verifies each part, then verifies the complete original when number is zero.
// The caller stages the output before making it available for download.
func (s *Service) Restore(ctx context.Context, id string, number int, dst io.Writer) error {
	ctx, err := s.begin(ctx, DownloadJob)
	if err != nil {
		return err
	}
	f, err := s.openRestore(ctx, id, number)
	if err != nil {
		return err
	}
	defer s.endRead(id)
	return restoreOrdered(ctx, s.store, f, number, dst, nil)
}

func restoreOrdered(ctx context.Context, store Store, f File, number int, dst io.Writer, progress PartProgress) error {
	whole := sha256.New()
	for i := range f.Parts {
		if number != 0 && number != i+1 {
			continue
		}
		if err := readPart(ctx, store, f, i, io.MultiWriter(dst, whole), progress); err != nil {
			return err
		}
	}
	if number == 0 && hex.EncodeToString(whole.Sum(nil)) != f.SHA256 {
		return ErrIntegrity
	}
	return nil
}

type boundedWriter struct {
	dst  io.Writer
	left int64
}

func (w *boundedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.left {
		return 0, ErrIntegrity
	}
	n, err := w.dst.Write(p)
	w.left -= int64(n)
	return n, err
}

func (s *Service) Delete(ctx context.Context, id string) error {
	ctx, err := s.begin(ctx, DeleteJob)
	if err != nil {
		return err
	}
	f, err := s.claim(id)
	if err != nil {
		return err
	}
	defer s.release(id)
	return s.remove(ctx, f)
}

func (s *Service) remove(ctx context.Context, f File) error {
	f.State = "deleting"
	if err := s.save(f); err != nil {
		return err
	}
	// Delete is idempotent. Keep the manifest until every part is gone.
	for i, p := range f.Parts {
		if err := s.store.Delete(ctx, f.Channel, partKey(f.ID, i+1), p.MessageID); err != nil {
			return err
		}
	}
	if f.ManifestID != 0 {
		if err := s.store.Delete(ctx, f.Channel, manifestKey(f.ID), f.ManifestID); err != nil {
			return err
		}
	}
	if s.index != nil {
		if err := s.index.remove(f); err != nil {
			return err
		}
	} else if err := os.Remove(filepath.Join(s.dir, manifestKey(f.ID))); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	s.mu.Lock()
	delete(s.files, f.ID)
	s.mu.Unlock()
	return nil
}

// Reindex runs offline from the CLI, before starting the HTTP server.
func (s *Service) Reindex(ctx context.Context) error {
	ctx, err := s.begin(ctx, ReindexJob)
	if err != nil {
		return err
	}
	return s.store.Manifests(ctx, func(channel, key string, id int64) error {
		if _, exists := s.Find(strings.TrimSuffix(key, ".json")); exists {
			return nil
		}
		var data bytes.Buffer
		if err := s.store.Get(ctx, channel, key, id, &boundedWriter{&data, MaxManifest}); err != nil {
			return err
		}
		var f File
		// In a shared history, the validated manifest identifies the original category.
		if json.Unmarshal(data.Bytes(), &f) != nil || f.validate() != nil ||
			(f.Channel != channel && !s.SharedChannel()) || manifestKey(f.ID) != key || f.State != "ready" {
			return fmt.Errorf("%w: %s", ErrIntegrity, key)
		}
		f.ManifestID = id
		return s.save(f)
	})
}
