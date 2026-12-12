package recall

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func runRuntimeRecall(t *testing.T, name string, cs []corpus, viewBytes, recallBytes, maxHits int) {
	var hit, n, viewOnly int
	for ci, c := range cs {
		msgs := make([]sessionstore.Message, len(c.turns))
		for i, tx := range c.turns {
			msgs[i] = sessionstore.Message{Seq: uint64(i + 1), Role: "user", Content: tx,
				Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: tx}}}
		}
		sid := fmt.Sprint(ci)
		m := NewMemory(fakeSource{sid: msgs}, DefaultSettings())
		m.Warm(sid)
		start, used := len(c.turns), 0
		for start > 0 && used+len(c.turns[start-1]) <= viewBytes {
			start--
			used += len(c.turns[start])
		}
		var view strings.Builder
		for _, tx := range c.turns[start:] {
			view.WriteString(strings.ToLower(tx))
			view.WriteByte('\n')
		}
		for _, q := range c.qs {
			if !eligible(c, q) {
				continue
			}
			n++
			a := strings.ToLower(strings.TrimSpace(q.answer))
			if strings.Contains(view.String(), a) {
				viewOnly++
				hit++
				continue
			}
			found, _ := m.Search(sid, q.question, maxHits*4)
			room, picked, ok := recallBytes, 0, false
			for _, h := range found {
				if picked >= maxHits {
					break
				}
				if int(h.Seq) > start {
					continue
				}
				line := len(h.Text) + 32
				if line > room {
					continue
				}
				room -= line
				picked++
				if strings.Contains(strings.ToLower(h.Text), a) {
					ok = true
				}
			}
			if ok {
				hit++
			}
		}
	}
	t.Logf("%-34s view %6dB recall %6dB: answer in prompt %.2f%% (%d/%d), view alone %.2f%%",
		name, viewBytes, recallBytes, 100*float64(hit)/float64(n), hit, n, 100*float64(viewOnly)/float64(n))
}

func TestBenchRuntimeRecall(t *testing.T) {
	var sets [][]corpus
	var names []string
	if os.Getenv("TIDE_BENCH_LOCOMO") != "" {
		sets, names = append(sets, locomoCorpora(t)), append(names, "locomo")
	}
	if os.Getenv("TIDE_BENCH_LME") != "" {
		sets, names = append(sets, lmeCorpora(t)), append(names, "lme")
	}
	for si, cs := range sets {
		for _, vb := range []int{8000, 32000} {
			for _, rb := range []int{4000, 8000, 16000, 25600} {
				runRuntimeRecall(t, names[si]+" runtime by bytes", cs, vb, rb, 1000)
			}
		}
	}
}
