package api

import (
	"net/http"
	"strconv"

	"github.com/yeixio/air-mixer/internal/service"
)

// exportConfig serves the stored servers, clients and routes as a portable
// JSON document.
func (a *API) exportConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := a.svc.ExportConfig(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

// importConfig validates and applies an exported configuration document.
// Records are upserted by ID; ?replace=true also deletes stored records
// that are absent from the document.
func (a *API) importConfig(w http.ResponseWriter, r *http.Request) {
	replace := false
	if v := r.URL.Query().Get("replace"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "replace must be true or false")
			return
		}
		replace = b
	}
	var cfg service.Config
	if !decode(w, r, &cfg) {
		return
	}
	res, err := a.svc.ImportConfig(r.Context(), &cfg, replace)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
