package server

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
)

func libraryAutoScrapeSettingKey(id int64) string {
	return "scrape.auto_new." + strconv.FormatInt(id, 10)
}

func (a *App) adminLibraryAutoScrape(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		apiError(c, http.StatusBadRequest, "invalid library id")
		return
	}
	libraries, err := a.db.Libraries()
	if err != nil {
		apiError(c, http.StatusInternalServerError, err.Error())
		return
	}
	found := false
	for _, library := range libraries {
		found = found || library.ID == id
	}
	if !found {
		apiError(c, http.StatusNotFound, "library not found")
		return
	}
	values, err := a.db.Settings()
	if err != nil {
		apiError(c, http.StatusInternalServerError, "library scraping setting unavailable")
		return
	}
	enabled, _ := strconv.ParseBool(values[libraryAutoScrapeSettingKey(id)])
	c.JSON(http.StatusOK, gin.H{"library_id": id, "enabled": enabled})
}

func (a *App) adminSetLibraryAutoScrape(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		apiError(c, http.StatusBadRequest, "invalid library id")
		return
	}
	data, raw, err := artworkObject(c.Request.Body)
	if err != nil || len(raw) != 1 || raw["enabled"] == nil {
		apiError(c, http.StatusBadRequest, "provide only enabled (boolean)")
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if json.Unmarshal(data, &req) != nil || req.Enabled == nil {
		apiError(c, http.StatusBadRequest, "enabled must be a boolean")
		return
	}
	if !a.admitAdminOperation(c) {
		return
	}
	libraries, err := a.db.Libraries()
	if err != nil {
		apiError(c, http.StatusInternalServerError, err.Error())
		return
	}
	found := false
	for _, library := range libraries {
		found = found || library.ID == id
	}
	if !found {
		apiError(c, http.StatusNotFound, "library not found")
		return
	}
	if err := a.db.SetSetting(libraryAutoScrapeSettingKey(id), strconv.FormatBool(*req.Enabled)); err != nil {
		apiError(c, http.StatusInternalServerError, "library scraping setting could not be saved")
		return
	}
	c.JSON(http.StatusOK, gin.H{"library_id": id, "enabled": *req.Enabled})
}
