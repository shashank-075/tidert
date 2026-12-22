package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A file grant lets the channels read one file a project gave for a message, outside any conversation. It holds its
// own end and works for that project and that file only.

const fileGrantLasts = 24 * time.Hour

func (d *Daemon) fileGrant(project, hash string, until time.Time) string {
	end := strconv.FormatInt(until.Unix(), 10)
	mac := hmac.New(sha256.New, d.signingKey())
	_, _ = fmt.Fprintf(mac, "tide/file-grant/v1\n%s\n%s\n%s", project, hash, end)
	return end + "." + hex.EncodeToString(mac.Sum(nil))
}

func (d *Daemon) fileGranted(grant, project, hash string, now time.Time) bool {
	end, _, _ := strings.Cut(grant, ".")
	unix, err := strconv.ParseInt(end, 10, 64)
	if err != nil || project == "" || now.Unix() > unix {
		return false
	}
	return hmac.Equal([]byte(grant), []byte(d.fileGrant(project, hash, time.Unix(unix, 0))))
}
