package backend

import (
	"strconv"

	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings/models"
)

// runsPerSession is how many requests one copy of a model serves at once: a session is safe to share, and two
// overlapping runs keep the processors busy between batches. Measured on 16 processors with 384 documents of 128
// tokens: one copy on 8 threads with two runs does 54 to 57 documents a second in 0.7 GB, four copies 47 in 2.1 GB.
const runsPerSession = 2

// maxThreads is where more threads stop paying for one run.
const maxThreads = 8

// poolSize is how many copies of a model to load and how many threads each gets: one copy, shared, unless
// TIDE_EMBED_SESSIONS asks for more. Every copy costs the model's full memory.
func poolSize(spec models.Spec, cpus int, override string) (sessions, threads int) {
	sessions = 1
	if n, err := strconv.Atoi(override); err == nil && n > 0 {
		sessions = n
	}
	limit := maxThreads
	if spec.Threads > 0 {
		limit = spec.Threads
	}
	return sessions, min(limit, max(1, cpus/sessions))
}
