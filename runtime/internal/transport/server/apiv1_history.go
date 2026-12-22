package server

import "github.com/tidert/tidert/runtime/internal/application/sessionstore"

func (d *Daemon) v1History(sid string, snap *sessionstore.SessionSnapshot) []sessionstore.Message {
	live := sessionstore.ClientMessages(snap.Messages)
	if snap.ContextCompaction == nil {
		return live
	}
	jres, err := sessionstore.ReadJSONL(d.sessionPaths.EventsFile(sid), sessionstore.JSONLBestEffort, "")
	if err != nil {
		return live
	}
	disk, _, _ := sessionstore.ReadSnapshot(d.sessionPaths.SessionDir(sid))
	full := sessionstore.TranscriptFromParts(disk, filterClientHidden(jres.Events))
	return sessionstore.ClientMessages(sessionstore.MergeMessagesBySeq(full, snap.Messages))
}

func v1ContextCompactions(snap *sessionstore.SessionSnapshot) int {
	n := snap.ContextCompactions
	if n == 0 && snap.ContextCompaction != nil {
		n = 1
	}
	return n
}
