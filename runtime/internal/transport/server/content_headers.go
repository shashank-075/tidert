package server

import (
	"mime"
	"path/filepath"
	"strings"
)

func formatContentDisposition(disposition, filename string) string {
	clean := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == 0 {
			return -1
		}
		return r
	}, filename)
	if clean == "" {
		clean = "download"
	}
	if v := mime.FormatMediaType(disposition, map[string]string{"filename": clean}); v != "" {
		return v
	}
	escaped := strings.ReplaceAll(strings.ReplaceAll(clean, `\`, `\\`), `"`, `\"`)
	return disposition + `; filename="` + escaped + `"`
}

func isActiveWebContent(contentType, ext string) bool {
	mt, _, _ := mime.ParseMediaType(contentType)
	mt = strings.ToLower(strings.TrimSpace(mt))
	switch mt {
	case "text/html", "application/xhtml+xml", "text/xml", "application/xml", "image/svg+xml", "text/javascript", "application/javascript":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".html", ".htm", ".xhtml", ".xml", ".svg", ".svgz":
		return true
	}
	return false
}

func isSVGContent(contentType, ext string) bool {
	mt, _, _ := mime.ParseMediaType(contentType)
	if strings.EqualFold(strings.TrimSpace(mt), "image/svg+xml") {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".svg", ".svgz":
		return true
	}
	return false
}

func withinDir(root, target string) (string, bool) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", false
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return "", false
	}
	sep := string(filepath.Separator)
	if targetAbs != rootAbs && !strings.HasPrefix(targetAbs, rootAbs+sep) {
		return "", false
	}
	if rootReal, rerr := filepath.EvalSymlinks(rootAbs); rerr == nil {
		if targetReal, terr := filepath.EvalSymlinks(targetAbs); terr == nil {
			if targetReal != rootReal && !strings.HasPrefix(targetReal, rootReal+sep) {
				return "", false
			}
			return targetReal, true
		}
	}
	return targetAbs, true
}
