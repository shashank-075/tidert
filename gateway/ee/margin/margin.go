// Package margin adds the developer's margin on top of what the models cost:
// one gateway-wide default, and one per model that wins over it.
package margin

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"sync/atomic"

	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/runtimesettings"
)

// DefaultKey is the runtime setting holding the gateway-wide margin, in
// percent, applied to models without their own.
const DefaultKey = "default_markup_percent"

// maxPercent bounds the margin: ten times the cost at most.
const maxPercent = 1000

var defaultPercent atomic.Uint64

func init() {
	models.SetMargin(models.Margin{Percent: percentFor, Check: check})
	runtimesettings.Register(runtimesettings.Setting{
		Key: DefaultKey,
		Spec: map[string]any{"key": DefaultKey, "group": "pricing", "kind": "float",
			"label": "Default margin (%)", "min": -100, "max": maxPercent,
			"description": "Added on top of the cost of every model without its own margin. Billed = cost × price multiplier × (1 + margin). Negative = a discount.",
			"implemented": true},
		Default: 0,
		Check: func(value []byte) string {
			v, ok := parse(value)
			if !ok {
				return DefaultKey + " must be a number of percent"
			}
			return check(v)
		},
		Apply: func(value []byte) {
			if v, ok := parse(value); ok {
				setDefault(v)
			}
		},
	})
}

func setDefault(v float64) { defaultPercent.Store(math.Float64bits(v)) }

func percentFor(own *float64) float64 {
	if own != nil {
		return *own
	}
	return math.Float64frombits(defaultPercent.Load())
}

// check refuses an impossible margin. A negative margin is a discount, down
// to -100% (free).
func check(percent float64) string {
	if percent < -100 || percent > maxPercent {
		return fmt.Sprintf("markup_percent must be between -100 and %d (got %g)", maxPercent, percent)
	}
	return ""
}

// parse reads a margin stored as a JSON number or numeric string.
func parse(raw []byte) (float64, bool) {
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return f, true
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if v, err := strconv.ParseFloat(s, 64); err == nil {
			return v, true
		}
	}
	return 0, false
}
