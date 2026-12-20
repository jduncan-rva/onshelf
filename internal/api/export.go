package api

import (
	"bytes"
	"net/http"
	"time"

	"github.com/jduncan-rva/onshelf/internal/export"
)

// serveExport sends a fully rendered export so a store error yields a normal
// JSON error instead of a truncated download.
func serveExport(w http.ResponseWriter, buf *bytes.Buffer, err error, contentType, name, ext string) {
	if err != nil {
		mapErr(w, err)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+"-"+time.Now().UTC().Format("2006-01-02")+"."+ext+`"`)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) handleExportStoryGraph(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	err := export.StoryGraphCSV(r.Context(), s.cfg.Library, currentUser(r).ID, &buf)
	serveExport(w, &buf, err, "text/csv; charset=utf-8", "onshelf-storygraph", "csv")
}

func (s *Server) handleExportJSON(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	err := export.JSONBackup(r.Context(), s.cfg.Library, *currentUser(r), &buf)
	serveExport(w, &buf, err, "application/json", "onshelf-backup", "json")
}
