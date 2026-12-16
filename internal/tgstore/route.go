package tgstore

import (
	"context"
	"io"
	"math/rand/v2"
	"path/filepath"
	"time"

	"github.com/gotd/td/tg"
	"worker-telegram-backup/internal/accounts"
	"worker-telegram-backup/internal/backup"
)

type route struct {
	manager  *Manager
	settings accounts.Routing
	threads  int
}

func capabilities(ch *tg.Channel) accounts.Permissions {
	if ch == nil || !readable(ch) {
		return accounts.Permissions{}
	}
	return accounts.Permissions{Upload: eligible(ch), Download: true, Stream: true, Delete: ch.Creator || ch.AdminRights.DeleteMessages}
}

func permits(p accounts.Permissions, j backup.Job) bool {
	switch j {
	case backup.UploadJob:
		return p.Upload
	case backup.DownloadJob:
		return p.Download
	case backup.StreamJob:
		return p.Stream
	case backup.DeleteJob:
		return p.Delete
	}
	return false
}

func (u *connection) available(s accounts.Routing, j backup.Job) error {
	if u == nil || u.store == nil || u.state != "online" || u.checkFailed {
		return ErrOffline
	}
	if !permits(s.Roles[u.account.ID], j) || !permits(capabilities(u.channels[s.Storage]), j) {
		return ErrAccess
	}
	if time.Now().Before(u.wait) {
		return ErrWait
	}
	return nil
}

type pinned struct {
	user *connection
	job  backup.Job
}
type pinKey struct{}

// The context is shared by preflight, all parts, the JSON manifest, and cleanup.
// Each HTTP Range is a new job. An in-flight job never switches accounts.
func (r *route) Begin(ctx context.Context, j backup.Job) (context.Context, error) {
	return r.begin(ctx, j, 0)
}

func (r *route) begin(ctx context.Context, j backup.Job, preferredDC int) (context.Context, error) {
	m := r.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	choices := make([]*connection, 0, len(m.users))
	history := j == backup.ReindexJob
	if history {
		j = backup.DownloadJob
	}
	var matching []*connection
	for _, u := range m.users {
		if history && u.account.Bot {
			continue
		}
		if u.available(r.settings, j) == nil {
			choices = append(choices, u)
			if preferredDC > 0 && u.dc == preferredDC {
				matching = append(matching, u)
			}
		}
	}
	// When no account matches, still try the explicitly requested pool.
	// Never resend a rejected upload on the user's home DC.
	if len(matching) > 0 {
		choices = matching
	}
	if len(choices) == 0 {
		if history {
			return ctx, ErrUserHistory
		}
		return ctx, ErrNoWorker
	}
	u := choices[rand.IntN(len(choices))]
	if j == backup.UploadJob {
		ctx = backup.WithUploader(ctx, u.account.UserID, u.account.Name)
	}
	return context.WithValue(ctx, pinKey{}, pinned{u, j}), nil
}
func (r *route) resolve(ctx context.Context, j backup.Job) (*Store, error) {
	p, ok := ctx.Value(pinKey{}).(pinned)
	if !ok || (p.job != j && !(p.job == backup.UploadJob && j == backup.DeleteJob)) {
		return nil, ErrAccess
	}
	m := r.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	u := p.user
	if m.users[u.account.ID] != u {
		return nil, ErrOffline
	}
	if err := u.available(r.settings, p.job); err != nil {
		return nil, err
	}
	st := *u.store
	st.channels = make(map[string]*tg.Channel, 2)
	cid := r.settings.Storage
	st.bind(u.channels[cid], cid, cid)
	if r.threads > 0 {
		st.threads = r.threads
	}
	return &st, nil
}
func (r *route) SharedChannel() bool                    { return true }
func (r *route) DownloadLimit() int                     { return r.manager.cfg.DownloadMaxThreads }
func (r *route) WithDownloadThreads(n int) backup.Store { cp := *r; cp.threads = n; return &cp }
func (r *route) CurrentDC() int {
	m := r.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if u := m.users[r.settings.Main]; u != nil && u.state == "online" {
		return u.dc
	}
	return 0
}
func (r *route) InspectDC(ctx context.Context) (backup.DCInfo, error) {
	return r.manager.AccountDC(ctx, r.settings.Main)
}
func (r *route) LookupDC(ctx context.Context, c string, refs []backup.DocumentRef) ([]int, error) {
	ctx, err := r.Begin(ctx, backup.DownloadJob)
	if err != nil {
		return nil, err
	}
	st, err := r.resolve(ctx, backup.DownloadJob)
	if err != nil {
		return nil, err
	}
	return st.LookupDC(ctx, c, refs)
}
func (r *route) DocumentSizes(ctx context.Context, c string, refs []backup.DocumentRef) ([]int64, error) {
	st, err := r.resolve(ctx, backup.DownloadJob)
	if err != nil {
		return nil, err
	}
	return st.DocumentSizes(ctx, c, refs)
}
func (r *route) BeginUploadDC(ctx context.Context, target backup.UploadTarget) (context.Context, func(), error) {
	ctx, err := r.begin(ctx, backup.UploadJob, target.DC)
	if err != nil {
		return ctx, nil, err
	}
	st, err := r.resolve(ctx, backup.UploadJob)
	if err != nil {
		return ctx, nil, err
	}
	return st.BeginUploadDC(ctx, target)
}

func (r *route) UploadPlan(count int) (int, int, string) {
	cfg := r.manager.cfg
	width, threads := cfg.UploadSettings.Plan(count)
	return width, threads, filepath.Join(cfg.DataDir, "tmp")
}

func (r *route) StagePart(ctx context.Context, c, key, name string, size int64, data io.Reader, threads int) (backup.PublishPart, error) {
	slots := r.manager.uploadSlots
	if err := slots.Acquire(ctx, int64(threads)); err != nil {
		return nil, err
	}
	defer slots.Release(int64(threads))
	st, err := r.resolve(ctx, backup.UploadJob)
	if err != nil {
		return nil, err
	}
	ctx = context.WithValue(ctx, uploadThreadsKey{}, threads)
	return stageDocument(ctx, st.client.API(), st.channels[c], key, name, size, io.TeeReader(data, r.counter(ctx)), st.client.Uploader())
}

func (r *route) Put(ctx context.Context, c, key, name string, size int64, data io.Reader) (backup.Receipt, error) {
	_, threads, _ := r.UploadPlan(1)
	publish, err := r.StagePart(ctx, c, key, name, size, data, threads)
	if err != nil {
		return backup.Receipt{}, err
	}
	return publish(ctx)
}
func (r *route) Delete(ctx context.Context, c, key string, id int64) error {
	st, err := r.resolve(ctx, backup.DeleteJob)
	if err != nil {
		return err
	}
	return st.Delete(ctx, c, key, id)
}
func (r *route) Get(ctx context.Context, c, key string, id int64, dst io.Writer) error {
	st, err := r.resolve(ctx, backup.DownloadJob)
	if err != nil {
		return err
	}
	return st.Get(ctx, c, key, id, io.MultiWriter(dst, r.counter(ctx)))
}
func (r *route) GetRange(ctx context.Context, c, key string, id, off, length int64, dst io.Writer) error {
	st, err := r.resolve(ctx, backup.StreamJob)
	if err != nil {
		return err
	}
	return st.GetRange(ctx, c, key, id, off, length, io.MultiWriter(dst, r.counter(ctx)))
}
func (r *route) Manifests(ctx context.Context, visit func(string, string, int64) error) error {
	st, err := r.resolve(ctx, backup.DownloadJob)
	if err != nil {
		return err
	}
	return st.Manifests(ctx, visit)
}

type counter struct {
	m *Manager
	p pinned
}

func (r *route) counter(ctx context.Context) counter {
	return counter{r.manager, ctx.Value(pinKey{}).(pinned)}
}
func (c counter) Write(p []byte) (int, error) {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	if c.p.job == backup.UploadJob {
		c.p.user.uploaded += int64(len(p))
	} else {
		c.p.user.downloaded += int64(len(p))
	}
	return len(p), nil
}
