package plugin

import (
	"path"
	"runtime/debug"
	"time"
)

// statusData is the status pageServer.file writes into status.html. It
// names files only, never a folder, an address or a token.
type statusData struct {
	Now      int64        `json:"now"`
	Build    string       `json:"build"`
	Settings statusSet    `json:"settings"`
	Server   statusServer `json:"server"`
	Queue    statusQueue  `json:"queue"`
	Syncs    []syncEntry  `json:"syncs"`
	Makes    []makeEntry  `json:"makes"`
	Data     statusDisk   `json:"data"`
}

type statusSet struct {
	Sync       bool `json:"sync"`
	Transcribe bool `json:"transcribe"`
	CheckOnly  bool `json:"check_only"`
	Recheck    bool `json:"recheck_synced"`
}

type statusServer struct {
	// State is "unset" with no address, else "up", "busy" or "away".
	State string `json:"state"`
	Since int64  `json:"since,omitempty"` // Unix seconds, for busy and away
	Until int64  `json:"until,omitempty"` // when a busy pause ends
	// Doing is what uploads now: "writing", "syncing", "checking" or "".
	Doing string `json:"doing,omitempty"`
}

type statusQueue struct {
	SyncsWaiting  int        `json:"syncs_waiting"`
	SyncsRunning  int        `json:"syncs_running"`
	MakesWaiting  int        `json:"makes_waiting"`
	Making        *statusRun `json:"making,omitempty"`
	ChecksWaiting int        `json:"checks_waiting"`
	// Uploads waiting for the server, by what they are for.
	UploadsWaiting map[string]int `json:"uploads_waiting"`
}

type statusRun struct {
	File     string `json:"file"`
	Language string `json:"language"`
}

type statusDisk struct {
	Total       int64      `json:"total"`
	TotalApprox bool       `json:"total_approx,omitempty"`
	Parts       []dataPart `json:"parts"`
}

// doingWords names what holds the upload slot, for the page.
var doingWords = [nPrios]string{prioMake: "writing", prioSync: "syncing", prioDetect: "checking"}

// statusData builds the status page's data.
func (a *app) statusData() any {
	d := statusData{Now: time.Now().Unix(),
		Settings: statusSet{Sync: a.set.Sync, Transcribe: a.set.Transcribe, CheckOnly: a.set.CheckOnly, Recheck: a.set.RecheckSynced}}
	if info, ok := debug.ReadBuildInfo(); ok {
		d.Build = buildHash(info)
	}
	if a.set.ASRURL == "" {
		d.Server.State = "unset"
	} else {
		q := a.queue.state()
		d.Server.State = q.State
		if !q.Since.IsZero() {
			d.Server.Since = q.Since.Unix()
		}
		if !q.Until.IsZero() {
			d.Server.Until = q.Until.Unix()
		}
		if q.Uploading {
			d.Server.Doing = doingWords[q.Holder]
		}
		d.Queue.UploadsWaiting = map[string]int{}
		for p, n := range q.Waiting {
			if n > 0 {
				d.Queue.UploadsWaiting[doingWords[p]] = n
			}
		}
	}
	a.mu.Lock()
	d.Queue.SyncsRunning = len(a.inFlight)
	d.Queue.SyncsWaiting = max(len(a.st.Pending)-len(a.inFlight), 0)
	a.mu.Unlock()
	if a.site != nil {
		n, r := a.site.queued()
		d.Queue.MakesWaiting = n
		if r != nil {
			d.Queue.Making = &statusRun{File: path.Base(r.Path), Language: r.Language}
		}
	}
	if a.detect != nil {
		d.Queue.ChecksWaiting = a.detect.waiting()
	}
	d.Syncs, d.Makes = a.status.recent()
	var total dataPart
	total, d.Data.Parts = dataUsage(a.dataDir)
	d.Data.Total, d.Data.TotalApprox = total.Bytes, total.Approx
	return d
}
