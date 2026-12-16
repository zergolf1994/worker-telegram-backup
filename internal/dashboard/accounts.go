package dashboard

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"worker-telegram-backup/internal/accounts"
	"worker-telegram-backup/internal/tgstore"
)

func (d *Server) routeKey() string {
	if d.accounts == nil {
		return ""
	}
	s := d.accounts.Selected()
	if s.Storage == 0 {
		return ""
	}
	return fmt.Sprintf("%d-%d", s.Storage, s.Revision)
}

func (d *Server) tryChangeRoute() bool {
	if !d.routes.TryLock() {
		return false
	}
	if d.jobs.busy() {
		d.routes.Unlock()
		return false
	}
	return true
}

func (d *Server) accountRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/accounts", func(w http.ResponseWriter, r *http.Request) {
		respond(w, 200, d.accounts.Snapshot())
	})
	mux.HandleFunc("POST /api/accounts/{action}", func(w http.ResponseWriter, r *http.Request) {
		typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if typ != "application/json" {
			respond(w, 415, map[string]string{"error": "ต้องส่งเป็น JSON"})
			return
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		dec.DisallowUnknownFields()
		read := func(dest any) bool {
			if dec.Decode(dest) != nil || dec.Decode(new(any)) != io.EOF {
				respond(w, 400, map[string]string{"error": "รูปแบบคำขอไม่ถูกต้อง"})
				return false
			}
			return true
		}
		var err error
		switch r.PathValue("action") {
		case "login":
			var p struct{ Action, Token, Password, BotToken string }
			if !read(&p) {
				return
			}
			var res tgstore.LoginStatus
			var e error
			if p.Action == "bot" && p.Password == "" && p.Token == "" {
				res, e = d.accounts.LoginBot(p.BotToken)
			} else if p.BotToken != "" || p.Action == "bot" {
				e = tgstore.ErrChallenge
			} else {
				res, e = d.accounts.LoginAction(p.Action, p.Token, p.Password)
			}
			if e != nil {
				failure(w, e)
				return
			}
			respond(w, 200, res)
			return
		case "dc":
			var p struct{ ID int64 }
			if !read(&p) {
				return
			}
			info, e := d.accounts.AccountDC(r.Context(), p.ID)
			if e != nil {
				if e == tgstore.ErrOffline || e == tgstore.ErrWait {
					failure(w, e)
				} else {
					dcError(w, e)
				}
				return
			}
			respond(w, 200, info)
			return
		case "check":
			var p struct{ Storage int64 }
			if !read(&p) {
				return
			}
			d.accounts.Check(r.Context(), p.Storage)
		case "settings":
			var s accounts.Routing
			if !read(&s) {
				return
			}
			if s.Storage > 0 {
				d.accounts.Check(r.Context(), s.Storage)
			}
			// Preserve open streams, upload cleanup, active read leases and deletion locks.
			if !d.tryChangeRoute() {
				respond(w, 409, map[string]string{"error": "มีงานใช้ไฟล์อยู่ รอให้งานเสร็จก่อนเปลี่ยนบัญชีหรือแชนแนล"})
				return
			}
			defer d.routes.Unlock()
			next, e := d.accounts.Configure(s)
			if e != nil {
				failure(w, e)
				return
			}
			d.service = next
		case "refresh", "forget":
			var p struct{ ID int64 }
			if !read(&p) {
				return
			}
			if r.PathValue("action") == "refresh" {
				err = d.accounts.Refresh(r.Context(), p.ID)
			} else {
				if !d.tryChangeRoute() {
					respond(w, 409, map[string]string{"error": "รอให้งานที่กำลังใช้ไฟล์เสร็จก่อนนำบัญชีออก"})
					return
				}
				defer d.routes.Unlock()
				err = d.accounts.Forget(p.ID)
			}
		default:
			http.NotFound(w, r)
			return
		}
		if err != nil {
			failure(w, err)
			return
		}
		respond(w, 200, d.accounts.Snapshot())
	})
}
