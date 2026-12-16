package dashboard

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"time"

	"worker-telegram-backup/internal/backup"
)

func (d *Server) dcInfo(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	info, err := d.service.InspectDC(ctx)
	if err != nil {
		dcError(w, err)
		return
	}
	respond(w, http.StatusOK, info)
}

func (d *Server) fileDC(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	file, err := d.service.CheckFileDC(ctx, r.PathValue("id"))
	if err != nil {
		dcError(w, err)
		return
	}
	respond(w, http.StatusOK, file)
}

func dcError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, backup.ErrNoDC):
		respond(w, http.StatusNotImplemented, map[string]string{"error": "โหมดในเครื่องไม่มีข้อมูล DC ของ Telegram"})
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, backup.ErrInvalid):
		failure(w, err)
	case errors.Is(err, backup.ErrBusy):
		respond(w, http.StatusConflict, map[string]string{"error": "กำลังตรวจ DC หรือจัดการไฟล์อยู่ ลองอีกครั้งเมื่อเสร็จ"})
	default:
		respond(w, http.StatusBadGateway, map[string]string{"error": "ตรวจ DC ไม่สำเร็จ ลองอีกครั้งภายหลัง ข้อมูลเดิมยังอยู่"})
	}
}
