package tgstore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"golang.org/x/sync/semaphore"

	"worker-telegram-backup/internal/accounts"
	"worker-telegram-backup/internal/backup"
	"worker-telegram-backup/internal/config"
)

type Manager struct {
	uploadSlots *semaphore.Weighted
	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	cfg         config.Config
	db          *accounts.DB
	mu          sync.Mutex
	users       map[int64]*connection
	selected    accounts.Routing
	login       *challenge
	pending     []accounts.Account
}
type connection struct {
	account              accounts.Account
	state                string
	dc                   int
	wait                 time.Time
	store                *Store
	channels             map[int64]*tg.Channel
	ready                chan struct{}
	cancel               context.CancelFunc
	refreshing           bool
	checked              int64
	checkFailed          bool
	storageIssues        map[int64]string
	uploaded, downloaded int64
}
type Channel struct {
	ID      int64                `json:"id"`
	Title   string               `json:"title"`
	Owner   bool                 `json:"owner"`
	Admin   bool                 `json:"admin"`
	CanPost bool                 `json:"canPost"`
	Allowed accounts.Permissions `json:"allowed"`
}
type Status struct {
	accounts.Account
	State         string           `json:"state"`
	DC            int              `json:"dc"`
	Retry         int              `json:"retry"`
	Channels      []Channel        `json:"channels"`
	Uploaded      int64            `json:"uploaded"`
	Downloaded    int64            `json:"downloaded"`
	Accessible    bool             `json:"accessible"`
	Checked       int64            `json:"checked"`
	CheckFailed   bool             `json:"checkFailed"`
	StorageIssues map[int64]string `json:"storageIssues,omitempty"`
}
type Pool struct {
	Upload   int `json:"upload"`
	Download int `json:"download"`
	Stream   int `json:"stream"`
	Delete   int `json:"delete"`
}
type Snapshot struct {
	Users    []Status         `json:"accounts"`
	Settings accounts.Routing `json:"settings"`
	Pool     Pool             `json:"pool"`
	CanWrite bool             `json:"canWrite"`
	CanRead  bool             `json:"canRead"`
}

var (
	ErrOffline  = errors.New("บัญชียังไม่พร้อมใช้งาน ตรวจการเชื่อมต่อและเลือกบัญชีอีกครั้ง")
	ErrAccess   = errors.New("บัญชีไม่มีสิทธิ์สำหรับงานที่เลือก ตรวจสมาชิก สิทธิ์ผู้ดูแล และการลบอัตโนมัติของ Storage")
	ErrNoWorker = errors.New("ไม่มีบัญชีที่พร้อมสำหรับงานนี้ ตรวจสิทธิ์และงานที่เปิดไว้ในหน้าจัดการบัญชี")
	ErrStale    = errors.New("การตั้งค่าถูกเปลี่ยนจากอีกหน้าต่าง กรุณาเปิดหน้าจัดการบัญชีอีกครั้ง")
	ErrWait     = errors.New("Telegram จำกัดการใช้งานชั่วคราว ดูเวลารอในหน้าบัญชี")
	ErrLogin    = errors.New("เซสชันหมดอายุ กรุณาเข้าสู่ระบบอีกครั้ง")
)

func NewManager(parent context.Context, cfg config.Config, db *accounts.DB) *Manager {
	ctx, cancel := context.WithCancel(parent)
	cfg.UploadSettings = cfg.UploadSettings.Effective()
	return &Manager{uploadSlots: semaphore.NewWeighted(int64(cfg.UploadMaxThreads)), ctx: ctx, cancel: cancel, cfg: cfg, db: db, users: make(map[int64]*connection)}
}
func (m *Manager) Close() { m.cancel(); m.wg.Wait() }

func (m *Manager) Open(connect bool) (*backup.Service, error) {
	selected, err := m.db.Routing()
	if err != nil {
		return nil, err
	}
	users, err := m.db.List()
	if err != nil {
		return nil, err
	}
	m.selected = selected
	s, err := m.service(selected)
	if err != nil {
		return nil, err
	}
	m.pending = users
	if connect {
		m.Activate()
	}
	return s, nil
}

// Activate after the previous manager has fully released the sessions.
func (m *Manager) Activate() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, u := range m.pending {
		m.connect(u)
	}
	m.pending = nil
}

func (m *Manager) SigningIn() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.login == nil {
		return false
	}
	m.login.mu.Lock()
	defer m.login.mu.Unlock()
	return m.login.status.State != "done" && m.login.status.State != "error"
}
func (m *Manager) service(s accounts.Routing) (*backup.Service, error) {
	return backup.OpenSQLite(m.db.DB, m.cfg.DataDir, s.Storage, s.Storage, &route{manager: m, settings: s}, m.cfg.PartSize)
}
func (m *Manager) Configure(s accounts.Routing) (*backup.Service, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.Revision != m.selected.Revision {
		return nil, ErrStale
	}
	if s.Storage <= 0 || m.users[s.Main] == nil {
		return nil, ErrAccess
	}
	if s.Roles == nil {
		s.Roles = map[int64]accounts.Permissions{}
	}
	s.Roles = maps.Clone(s.Roles)
	var valid bool
	for id, p := range s.Roles {
		u := m.users[id]
		if u == nil {
			return nil, ErrAccess
		}
		if p == (accounts.Permissions{}) {
			continue
		}
		if u.state != "online" || u.store == nil || u.checkFailed {
			if m.selected.Storage == s.Storage && m.selected.Roles[id] == p {
				continue
			}
			return nil, ErrOffline
		}
		allowed := capabilities(u.channels[s.Storage])
		if p.Upload && !allowed.Upload || p.Download && !allowed.Download || p.Stream && !allowed.Stream || p.Delete && !allowed.Delete {
			return nil, ErrAccess
		}
		valid = true
	}
	if !valid {
		return nil, ErrAccess
	}
	s.Revision++
	service, err := m.service(s)
	if err != nil {
		return nil, err
	}
	if err = m.db.SaveRouting(s); err != nil {
		return nil, err
	}
	m.selected = s
	return service, nil
}

func (m *Manager) Selected() accounts.Routing {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.selected
	s.Roles = maps.Clone(s.Roles)
	return s
}
func (m *Manager) WaitReady(ctx context.Context) error {
	m.mu.Lock()
	var list []chan struct{}
	for _, u := range m.users {
		list = append(list, u.ready)
	}
	m.mu.Unlock()
	for _, ready := range list {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ready:
		}
	}
	return nil
}
func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := Snapshot{Settings: m.selected, Users: []Status{}}
	result.Settings.Roles = maps.Clone(m.selected.Roles)
	for _, u := range m.users {
		a := Status{Account: u.account, State: u.state, DC: u.dc, Channels: []Channel{}, Uploaded: u.uploaded, Downloaded: u.downloaded, Checked: u.checked, CheckFailed: u.checkFailed, StorageIssues: maps.Clone(u.storageIssues)}
		if delay := time.Until(u.wait); delay > 0 {
			a.Retry = int(delay/time.Second) + 1
		}
		for _, c := range u.channels {
			_, admin := c.GetAdminRights()
			a.Channels = append(a.Channels, Channel{ID: c.ID, Title: c.Title, Owner: c.Creator, Admin: admin, CanPost: c.Creator || c.AdminRights.PostMessages, Allowed: capabilities(c)})
		}
		a.Accessible = u.state == "online" && !u.checkFailed && capabilities(u.channels[m.selected.Storage]).Download
		sort.Slice(a.Channels, func(i, j int) bool { return a.Channels[i].ID < a.Channels[j].ID })
		result.Users = append(result.Users, a)
		if u.available(m.selected, backup.UploadJob) == nil {
			result.Pool.Upload++
		}
		if u.available(m.selected, backup.DownloadJob) == nil {
			result.Pool.Download++
		}
		if u.available(m.selected, backup.StreamJob) == nil {
			result.Pool.Stream++
		}
		if u.available(m.selected, backup.DeleteJob) == nil {
			result.Pool.Delete++
		}
	}
	sort.Slice(result.Users, func(i, j int) bool { return result.Users[i].ID < result.Users[j].ID })
	result.CanWrite = result.Pool.Upload > 0
	result.CanRead = result.Pool.Download > 0
	return result
}
func displayName(u *tg.User) string {
	if u.Bot && u.Username != "" {
		return "@" + u.Username
	}
	if n := strings.TrimSpace(u.FirstName + " " + u.LastName); n != "" {
		return n
	}
	return fmt.Sprintf("Telegram %d", u.ID)
}

// connect is called with the manager lock held. Each client owns exactly one session.
func (m *Manager) connect(a accounts.Account) {
	ctx, cancel := context.WithCancel(m.ctx)
	u := &connection{account: a, state: "connecting", ready: make(chan struct{}), cancel: cancel}
	m.users[a.ID] = u
	m.wg.Go(func() {
		defer cancel()
		watch := telegram.MiddlewareFunc(func(next tg.Invoker) telegram.InvokeFunc {
			return func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
				err := next.Invoke(ctx, in, out)
				if wait, ok := tgerr.AsFloodWait(err); ok {
					m.mu.Lock()
					if until := time.Now().Add(wait); until.After(u.wait) {
						u.wait = until
					}
					m.mu.Unlock()
				}
				return err
			}
		})
		cli := telegram.NewClient(m.cfg.APIID, m.cfg.APIHash, telegram.Options{UploadPoolSize: int64(min(m.cfg.UploadConnections, m.cfg.UploadMaxThreads)), SessionStorage: m.db.Session(a.ID), NoUpdates: true, Middlewares: []telegram.Middleware{watch}})
		err := cli.Run(ctx, func(ctx context.Context) error {
			init, done := context.WithTimeout(ctx, 90*time.Second)
			defer done()
			status, err := cli.Auth().Status(init)
			if err != nil {
				return err
			}
			if !status.Authorized || status.User == nil {
				return ErrLogin
			}
			user := status.User
			if user.Bot != a.Bot {
				return ErrLogin
			}
			name := displayName(user)
			if err = m.db.Identify(a.ID, user.ID, name); err != nil {
				return err
			}
			m.mu.Lock()
			u.account.Name = name
			u.account.UserID = user.ID
			m.mu.Unlock()
			storage := m.Selected().Storage
			var channels map[int64]*tg.Channel
			var checkErr error
			var issues map[int64]string
			if user.Bot {
				channels, issues, checkErr = botStorage(init, cli.API(), user.ID, storage, nil)
			} else {
				channels, err = discover(init, cli)
				if err != nil {
					return err
				}
				checkErr = checkStorage(init, cli.API(), channels, storage)
			}
			done()
			limit := m.cfg.DownloadMaxThreads
			store := &Store{uploadConnections: int64(min(m.cfg.UploadConnections, m.cfg.UploadMaxThreads)), client: cli, watch: watch, threads: m.cfg.DownloadThreads, limit: limit, restores: downloader.NewScheduler(downloader.SchedulerOptions{Start: limit, Max: limit})}
			dc := store.CurrentDC()
			m.mu.Lock()
			u.store = store
			u.checked = time.Now().Unix()
			u.checkFailed = checkErr != nil
			u.storageIssues = issues
			u.channels = channels
			u.state = "online"
			u.dc = dc
			close(u.ready)
			m.mu.Unlock()
			<-ctx.Done()
			return ctx.Err()
		})
		m.mu.Lock()
		defer m.mu.Unlock()
		if u.store == nil {
			close(u.ready)
		}
		u.store = nil
		u.state = "offline"
		if errors.Is(err, ErrLogin) || tgerr.Is(err, "AUTH_KEY_UNREGISTERED", "SESSION_REVOKED", "SESSION_EXPIRED") {
			u.state = "expired"
		}
	})
}
func (m *Manager) Refresh(ctx context.Context, id int64) error {
	return m.refresh(ctx, id, m.Selected().Storage)
}
func (m *Manager) refresh(ctx context.Context, id, storage int64) error {
	m.mu.Lock()
	u := m.users[id]
	if u == nil {
		m.mu.Unlock()
		return ErrOffline
	}
	if time.Now().Before(u.wait) {
		m.mu.Unlock()
		return ErrWait
	}
	if u.state == "connecting" || u.refreshing {
		m.mu.Unlock()
		return backup.ErrBusy
	}
	if u.store == nil {
		m.connect(u.account)
		m.mu.Unlock()
		return nil
	}
	u.refreshing = true
	cli := u.store.client
	isBot, selected := u.account.Bot, m.selected.Storage
	botID, previous := u.account.UserID, u.channels
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var channels map[int64]*tg.Channel
	var err error
	var issues map[int64]string
	if isBot {
		channels, issues, err = botStorage(ctx, cli.API(), botID, storage, previous[storage])
		// Probe the active destination independently of a new, unsaved selection.
		if selected > 0 && selected != storage {
			if err == nil {
				active, activeIssues, activeErr := botStorage(ctx, cli.API(), botID, selected, previous[selected])
				maps.Copy(channels, active)
				maps.Copy(issues, activeIssues)
				err = activeErr
			} else if previous[selected] != nil {
				channels[selected] = previous[selected]
			}
		}
	} else {
		channels, err = discover(ctx, cli)
		if err == nil {
			err = checkStorage(ctx, cli.API(), channels, storage)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u.refreshing = false
	if dc := cli.Config().ThisDC; dc > 0 {
		u.dc = dc
	}
	u.checkFailed = err != nil
	u.storageIssues = issues
	if err == nil || isBot {
		u.channels = channels
		u.checked = time.Now().Unix()
	}
	return err
}
