package admin

import (
	"bytes"
	"net/http"

	"github.com/TUM-Dev/Campus-Backend/server/model"
)

type page struct {
	Title, Nav, Subject, CSRF string
}

func basePage(title, nav string, session model.AdminSession) page {
	return page{Title: title, Nav: nav, Subject: session.Subject, CSRF: session.CSRFToken}
}

func (s *server) render(w http.ResponseWriter, name string, data any) {
	s.renderStatus(w, http.StatusOK, name, data)
}

func (s *server) renderStatus(w http.ResponseWriter, status int, name string, data any) {
	var body bytes.Buffer
	if err := s.templates.ExecuteTemplate(&body, name, data); err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body.Bytes())
}

func (s *server) dashboard(w http.ResponseWriter, r *http.Request, session model.AdminSession) {
	s.render(w, "dashboard", basePage("System status", "status", session))
}
