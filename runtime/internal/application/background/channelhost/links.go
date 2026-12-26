package channelhost

import (
	"context"
	"errors"
	"net/http"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
)

// ErrNoInstance says that a project has no such channel instance.
var ErrNoInstance = errors.New("no such channel instance in this project")

// Project returns the id of the project whose key an instance acts with.
func (a *API) Project(ctx context.Context, instance string) (string, error) {
	key := a.key(instance)
	if key == "" {
		return "", ErrNoInstance
	}
	if id, ok := a.projects.Load(key); ok {
		return id.(string), nil
	}
	var me struct {
		Project struct {
			ID string `json:"id"`
		} `json:"project"`
	}
	if err := a.call(ctx, http.MethodGet, instance, Person{}, "/v1/me", "", nil, &me); err != nil {
		return "", err
	}
	if me.Project.ID == "" {
		return "", ErrNoInstance
	}
	a.projects.Store(key, me.Project.ID)
	return me.Project.ID, nil
}

// owned refuses an instance whose users are those of another project: linking a sender there would give a stranger the
// rights of one of them.
func (m *Manager) owned(ctx context.Context, project, instance string) error {
	owner, err := m.project(ctx, instance)
	if err != nil {
		return err
	}
	if project == "" || owner != project {
		return ErrNoInstance
	}
	return nil
}

func (m *Manager) NewCode(ctx context.Context, project, instance, userID string, about []byte, lasts time.Duration) (string, error) {
	if err := m.owned(ctx, project, instance); err != nil {
		return "", err
	}
	return m.people.NewCode(ctx, instance, userID, about, lasts)
}

func (m *Manager) SetLink(ctx context.Context, project, instance, sender, userID string, about []byte) (*cq.Link, error) {
	if err := m.owned(ctx, project, instance); err != nil {
		return nil, err
	}
	sender, err := m.host.senderID(ctx, instance, sender)
	if err != nil {
		return nil, err
	}
	if err := m.people.links.Assign(ctx, instance, sender, userID, about); err != nil {
		return nil, err
	}
	return m.people.links.Link(ctx, instance, sender)
}

func (m *Manager) Link(ctx context.Context, project, instance, sender string) (*cq.Link, error) {
	if err := m.owned(ctx, project, instance); err != nil {
		return nil, err
	}
	sender, err := m.host.senderID(ctx, instance, sender)
	if err != nil {
		return nil, err
	}
	return m.people.links.Link(ctx, instance, sender)
}

func (m *Manager) Links(ctx context.Context, project, instance, userID, after string, limit int) ([]cq.Link, error) {
	if err := m.owned(ctx, project, instance); err != nil {
		return nil, err
	}
	return m.people.links.ListLinks(ctx, instance, userID, after, limit)
}

func (m *Manager) DeleteLink(ctx context.Context, project, instance, sender string) error {
	if err := m.owned(ctx, project, instance); err != nil {
		return err
	}
	sender, err := m.host.senderID(ctx, instance, sender)
	if err != nil {
		return err
	}
	return m.people.links.DeleteLink(ctx, instance, sender)
}

// ForgetUser removes a deleted user of a project from all its instances.
func (m *Manager) ForgetUser(ctx context.Context, project, userID string) error {
	m.mu.RLock()
	all := make([]string, 0, len(m.keys))
	for id := range m.keys {
		all = append(all, id)
	}
	m.mu.RUnlock()
	var own []string
	for _, id := range all {
		switch owner, err := m.project(ctx, id); {
		case errors.Is(err, ErrNoInstance):
		case err != nil:
			return err
		case owner == project:
			if err := m.removeAccountsOf(ctx, project, id, userID); err != nil {
				return err
			}
			own = append(own, id)
		}
	}
	if len(own) == 0 {
		return nil
	}
	return m.people.links.ForgetUser(ctx, own, userID)
}
