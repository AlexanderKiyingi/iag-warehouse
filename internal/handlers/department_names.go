package handlers

import (
	"bytes"
	"strings"

	"github.com/gin-gonic/gin"

	"iag-warehouse/backend/internal/deptnames"
	"iag-warehouse/backend/internal/store"
)

// departmentNames adds department_name (and to_/from_department_name,
// dept_name) beside every department code in a JSON response, so no handler
// has to remember to. Departments are stored as HR codes (migration 044); a
// person reads the name.
//
// Only JSON bodies that mention a department key are rewritten; anything else
// (PDFs, CSV, slips) streams through untouched. The names come from the
// store's cached copy of HR's departments.
func (a *API) departmentNames() gin.HandlerFunc {
	return func(c *gin.Context) {
		w := &deptNameWriter{ResponseWriter: c.Writer}
		c.Writer = w
		c.Next()
		c.Writer = w.ResponseWriter
		if w.passthrough || w.buf.Len() == 0 {
			return
		}
		body := w.buf.Bytes()
		names := map[string]string{}
		if a.Store != nil {
			names = a.Store.DepartmentNames(c.Request.Context())
		}
		body = deptnames.AnnotateJSON(body, func(code string) string { return store.DepartmentName(names, code) })
		_, _ = w.ResponseWriter.Write(body)
	}
}

// deptNameWriter holds back a JSON body until the handler is done. It decides
// on the first write: a JSON body is buffered, anything else is written
// straight through.
type deptNameWriter struct {
	gin.ResponseWriter
	buf         bytes.Buffer
	decided     bool
	passthrough bool
}

func (w *deptNameWriter) decide() {
	if w.decided {
		return
	}
	w.decided = true
	w.passthrough = !strings.Contains(w.Header().Get("Content-Type"), "application/json")
}

func (w *deptNameWriter) Write(b []byte) (int, error) {
	w.decide()
	if w.passthrough {
		return w.ResponseWriter.Write(b)
	}
	return w.buf.Write(b)
}

func (w *deptNameWriter) WriteString(s string) (int, error) {
	w.decide()
	if w.passthrough {
		return w.ResponseWriter.WriteString(s)
	}
	return w.buf.WriteString(s)
}

// Flush means the handler is streaming: stop buffering.
func (w *deptNameWriter) Flush() {
	if !w.passthrough && w.buf.Len() > 0 {
		_, _ = w.ResponseWriter.Write(w.buf.Bytes())
		w.buf.Reset()
	}
	w.decided, w.passthrough = true, true
	w.ResponseWriter.Flush()
}
