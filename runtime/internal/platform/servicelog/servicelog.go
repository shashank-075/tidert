// Package servicelog gives a program run by the operating system's service manager its log.
package servicelog

import "github.com/kardianos/service"

// For returns the service manager's log, or the console where there is none. In a container the first process starts its
// children as if it were the service manager, and there is no system log to write to.
func For(s service.Service) service.Logger {
	l, err := s.Logger(nil)
	if err != nil {
		return service.ConsoleLogger
	}
	return l
}
