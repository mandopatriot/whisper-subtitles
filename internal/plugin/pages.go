package plugin

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// The status page (pages.add). HolyArrs shows it in a sandboxed frame with
// no network of its own and asks the plugin for each file through the pages
// hook. HolyArrs serves plugin page files with Cross-Origin-Resource-Policy
// same-origin, and the frame's origin is opaque, so a script, style or
// picture the page loads from its own address is blocked: only the page
// itself arrives. So the status is written into status.html each time it is
// asked for, and the page reloads itself to refresh.
const (
	pagesHookPath = "/api/v1/plugin-hooks/pages"
	statusPageID  = "status"
	statusHTML    = "status.html"
	statusPageMax = 1 << 20
	// statusMark is where status.html takes the status.
	statusMark = "<!--whisper-status-->"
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
	answerWait                         time.Duration // between answer tries
}

func newPageServer(ha *HolyArrs, status func() any, logf func(string, ...any)) *pageServer {
	return &pageServer{ha: ha, status: status, logf: logf, authWait: time.Minute, firstBackoff: time.Second, maxBackoff: 30 * time.Second, answerWait: 300 * time.Millisecond}
}

// file answers one ask for path.
func (p *pageServer) file(path string) pageFile {
	if path != statusHTML {
		return pageFile{Status: http.StatusNotFound}
	}
	// json.Marshal escapes <, > and &, so the data can't end the script.
	b, err := json.Marshal(p.status())
	if err == nil && len(b) > statusPageMax {
		err = fmt.Errorf("the status is %d bytes, over %d", len(b), statusPageMax)
	}
	if err != nil {
		p.logf("status page: %v", err)
		return pageFile{Status: http.StatusInternalServerError}
	}
	data := append(append([]byte("<script>window.whisperStatus = "), b...), ";</script>"...)
	return pageFile{Status: http.StatusOK, Type: "text/html", Body: bytes.Replace(statusPage, []byte(statusMark), data, 1)}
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
		p.answer(ctx, j.ID, ans)
	}
}

// answer sends one file, trying again on a network or server error: HolyArrs
// waits 10 seconds for it. A 4xx (the ask is gone, or refused) is only
// logged.
func (p *pageServer) answer(ctx context.Context, jobID string, f pageFile) {
	for try := 1; ; try++ {
		err := p.ha.answerHookJob(ctx, pagesHookPath, jobID, f, "")
		if err == nil || ctx.Err() != nil {
			return
		}
		var ae *APIError
		if try >= answerTries || errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 {
			p.logf("answering a status page ask: %v", err)
			return
		}
		sleepCtx(ctx, p.answerWait)
	}
}
