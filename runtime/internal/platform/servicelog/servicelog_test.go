package servicelog

import (
	"errors"
	"testing"

	"github.com/kardianos/service"
)

type fake struct {
	service.Service
	log service.Logger
	err error
}

func (f fake) Logger(chan<- error) (service.Logger, error) { return f.log, f.err }

type systemLog struct{ service.Logger }

func TestFor(t *testing.T) {
	if got := For(fake{err: errors.New("Unix syslog delivery error")}); got != service.ConsoleLogger {
		t.Errorf("without a system log: %T, want the console", got)
	}
	want := &systemLog{}
	if got := For(fake{log: want}); got != service.Logger(want) {
		t.Errorf("with a system log: %T, want it", got)
	}
}
