package dashboard

import (
	"encoding/json"
	"net/http"

	"worker-telegram-backup/internal/backup"
)

func (d *Server) benchmark(w http.ResponseWriter, r *http.Request) {
	started := false
	enc := json.NewEncoder(w)
	err := d.service.Benchmark(r.Context(), r.PathValue("id"), d.staging, func(e backup.BenchmarkEvent) error {
		if !started {
			w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
			started = true
		}
		if err := enc.Encode(e); err != nil {
			return err
		}
		return http.NewResponseController(w).Flush()
	})
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		if !started {
			failure(w, err)
			return
		}
		_, message := failureDetails(err)
		_ = enc.Encode(map[string]string{"error": message})
		return
	}
	_ = enc.Encode(map[string]bool{"complete": true})
}
