package plugin

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// The status page (pages.add). HolyArrs shows it in a sandboxed frame that
// has no network of its own, and asks the plugin for each file through the
// pages hook. status.html is fixed; status.js is the current status, built
// for each ask, which the page loads again every 15 seconds while it shows.
const (
	pagesHookPath = "/api/v1/plugin-hooks/pages"
	statusPageID  = "status"
	statusHTML    = "status.html"
	statusJS      = "status.js"
	statusPageMax = 1 << 20
)

//go:embed page/status.html
var statusPage []byte

// pagesDecl is what the plugin declares: one page.
var pagesDecl = []map[string]string{{"id": statusPageID, "title": "Whisper Subtitles", "file": statusHTML}}

// pageFile is a page file's answer; Body goes out as base64.
type pageFile struct {
	Status int    `json:"status"`
	Type   string `json:"type,omitempty"`
	Body   []byte `json:"body,omitempty"`
}

// pageServer answers the pages hook.
type pageServer struct {
	ha     *HolyArrs
	status func() any // the status page's data
	logf   func(string, ...any)

	authWait, firstBackoff, maxBackoff time.Duration
}

func newPageServer(ha *HolyArrs, status func() any, logf func(string, ...any)) *pageServer {
	return &pageServer{ha: ha, status: status, logf: logf, authWait: time.Minute, firstBackoff: time.Second, maxBackoff: 30 * time.Second}
}

// file answers one ask for path.
func (p *pageServer) file(path string) pageFile {
	switch path {
	case statusHTML:
		return pageFile{Status: http.StatusOK, Type: "text/html", Body: statusPage}
	case statusJS:
		b, err := json.Marshal(p.status())
		if err != nil || len(b) > statusPageMax {
			return pageFile{Status: http.StatusInternalServerError}
		}
		var out bytes.Buffer
		out.WriteString("window.whisperStatus = ")
		out.Write(b) // json.Marshal escapes <, > and &, so this stays one statement
		out.WriteString(";\n")
		return pageFile{Status: http.StatusOK, Type: "text/javascript", Body: out.Bytes()}
	}
	return pageFile{Status: http.StatusNotFound}
}

// run declares the page and answers asks until ctx ends. Without pages.add
// approved, HolyArrs refuses both; it is tried again every authWait.
func (p *pageServer) run(ctx context.Context) {
	declared, refused := false, false
	backoff := p.firstBackoff
	for ctx.Err() == nil {
		var err error
		if !declared {
			b, _ := json.Marshal(pagesDecl)
			if err = p.ha.do(ctx, http.MethodPut, pagesHookPath, bytes.NewReader(b), nil); err == nil {
				declared = true
			}
		}
		var j hookJob
		var ok bool
		if err == nil {
			j, ok, err = p.ha.nextHookJob(ctx, pagesHookPath, "status page")
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			var ae *APIError
			if errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden) {
				if !refused {
					p.logf("HolyArrs refused the status page (%v); approve Add pages for this plugin to see it. Trying again every %s", err, p.authWait)
					refused = true
				}
				declared = false
				sleepCtx(ctx, p.authWait)
				continue
			}
			p.logf("asking HolyArrs for status page files: %v; trying again in %s", err, backoff)
			sleepCtx(ctx, backoff)
			backoff = min(backoff*2, p.maxBackoff)
			continue
		}
		if refused {
			p.logf("HolyArrs accepts the status page again")
		}
		backoff, refused = p.firstBackoff, false
		if !ok {
			continue
		}
		var ask struct {
			Path string `json:"path"`
		}
		ans := pageFile{Status: http.StatusNotFound}
		if j.Op == "file" && json.Unmarshal(j.Payload, &ask) == nil {
			ans = p.file(ask.Path)
		}
		if err := p.ha.answerHookJob(ctx, pagesHookPath, j.ID, ans, ""); err != nil && ctx.Err() == nil {
			p.logf("answering a status page ask: %v", err)
		}
	}
}
