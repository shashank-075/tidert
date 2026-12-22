package channel

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Version is a protocol version, written "1" or "1.2".
type Version struct {
	Major int
	Minor int
}

func ParseVersion(s string) (Version, error) {
	major, minor, hasMinor := strings.Cut(strings.TrimSpace(s), ".")
	v := Version{}
	var err error
	if v.Major, err = strconv.Atoi(major); err != nil || v.Major < 0 {
		return Version{}, fmt.Errorf("protocol version %q: want \"1\" or \"1.2\"", s)
	}
	if hasMinor {
		if v.Minor, err = strconv.Atoi(minor); err != nil || v.Minor < 0 {
			return Version{}, fmt.Errorf("protocol version %q: want \"1\" or \"1.2\"", s)
		}
	}
	return v, nil
}

func (v Version) String() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

func (v Version) MarshalJSON() ([]byte, error) { return json.Marshal(v.String()) }

func (v *Version) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	parsed, err := ParseVersion(s)
	if err != nil {
		return err
	}
	*v = parsed
	return nil
}

// Supported lists the protocol versions a host of this release accepts: its own major version and the one before.
func Supported() []Version {
	out := []Version{Protocol}
	if Protocol.Major > 1 {
		out = append(out, Version{Major: Protocol.Major - 1})
	}
	return out
}

// Negotiate picks the plugin's version against what the host offers: the same major version, the lower minor one.
func Negotiate(host []Version, plugin Version) (Version, error) {
	for _, h := range host {
		if h.Major == plugin.Major {
			return Version{Major: h.Major, Minor: min(h.Minor, plugin.Minor)}, nil
		}
	}
	names := make([]string, len(host))
	for i, h := range host {
		names[i] = h.String()
	}
	return Version{}, errors.New("this plugin speaks channel protocol " + plugin.String() + "; this runtime speaks " + strings.Join(names, ", "))
}
