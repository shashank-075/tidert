package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/application/background/channelhost"
	"github.com/tidert/tidert/runtime/internal/application/background/channels"
	"github.com/tidert/tidert/runtime/internal/application/background/daemonclient"
	"github.com/tidert/tidert/runtime/internal/application/background/discovery"
	"github.com/tidert/tidert/runtime/internal/application/background/service"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/channelstore"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// channelPlugins returns nil when the channel_plugins gate is off: nothing is created and no route is added.
func channelPlugins(cfg service.Config, db *gorm.DB, client *daemonclient.Client, log *slog.Logger) (service.Channels, error) {
	if on, _ := strconv.ParseBool(os.Getenv(channels.PluginsEnv)); !on {
		return nil, nil
	}
	store, err := channelstore.New(db)
	if err != nil {
		return nil, fmt.Errorf("channel plugins: %w", err)
	}
	secret := func(app, key string) (string, error) {
		return client.AppChannelSecret(context.Background(), app, key)
	}
	wanted := func() ([]channelhost.Wanted, error) {
		apps, err := discovery.ScanApps(cfg.AppsDir)
		if err != nil {
			return nil, err
		}
		var out []channelhost.Wanted
		for _, p := range discovery.PluginProviders(apps, os.Getenv, secret) {
			id := p.AppID + "." + p.Name
			users := p.Conversation.Users
			spec := channelhost.InstanceSpec{ID: id, App: p.AppID, Channel: p.Channel, Users: channelhost.Users{
				Mode: channelhost.UsersMode(users.Mode), Allow: users.Allow,
				UnknownText: users.UnknownText, LinkedText: users.LinkedText, BadCodeText: users.BadCodeText,
				Resolver: channelhost.Resolver{URL: users.Resolver.URL, Secret: users.Resolver.Secret, Apps: users.Resolver.Apps},
			}}
			timeout, err := users.Resolver.Wait()
			if err != nil && p.Err == nil {
				p.Err = err
			}
			spec.Users.Resolver.Timeout = timeout
			if p.Err == nil && spec.Users.Mode == channelhost.UsersResolver && users.Resolver.Secret == "" {
				p.Err = errors.New("the secret of the resolver is not set")
			}
			// Open without its key, a channel would take messages that it cannot give to the app.
			if p.Err == nil && p.Conversation.Key == "" && spec.Users.Mode != channelhost.UsersResolver {
				p.Err = errors.New("conversation.key is not set")
			}
			idle, most, err := p.Conversation.Batch.Durations()
			if err != nil && p.Err == nil {
				p.Err = err
			}
			spec.Events = channelhost.EventSink{URL: p.Conversation.Events.URL, Secret: p.Conversation.Events.Secret, Types: p.Conversation.Events.Types}
			if p.Err == nil && spec.Events.URL != "" && spec.Events.Secret == "" {
				p.Err = errors.New("the secret of the events address is not set")
			}
			spec.Batch = channelhost.Batch{Idle: idle, Max: most}
			if err := p.Conversation.Validate(); err != nil && p.Err == nil {
				p.Err = err
			}
			spec.Texts = channelTexts(p.Conversation.Texts)
			spec.LastOnly = p.Conversation.Answers == channels.AnswersLast
			spec.StopWords = p.Conversation.StopWords
			spec.HumanPause, _ = p.Conversation.HumanPauseFor()
			if cfg.PublicURL != "" {
				spec.Instance.WebhookURL = strings.TrimRight(cfg.PublicURL, "/") + "/channels/" + id
			}
			out = append(out, channelhost.Wanted{Spec: spec, Values: p.Config, Key: p.Conversation.Key, Accounts: p.Accounts, Err: p.Err})
		}
		return out, nil
	}
	people := channelhost.NewDirectory(store)
	manager := channelhost.NewManager(people, wanted, time.Duration(max(cfg.RescanSec, 1))*time.Second)
	api := channelhost.NewAPI(cfg.DaemonURL, manager.Key)
	host := channelhost.NewHost(store, channel.Catalog{Dirs: channelDirs()}, people, api,
		channelhost.Settings{Turns: cfg.ChannelTurns, Sends: cfg.ChannelSends, Plugin: channelhost.Options{Log: log}})
	api.Renew = host.Renew
	log.Info("background: channel plugins are on (experimental)", "dirs", channelDirs())
	manager.Serve(host, api)
	sealer, err := mcpoauth.NewSealer(mcpoauth.DefaultKeyPath())
	if err != nil {
		return nil, fmt.Errorf("channel plugins: the key that encrypts the accounts: %w", err)
	}
	return manager.WithAccounts(store, sealer), nil
}

func channelTexts(t channels.TextsConfig) channelhost.Texts {
	return channelhost.Texts{
		Failed: t.Failed, FileFailed: t.FileFailed, NoAnswer: t.NoAnswer, Group: t.Group, Stopped: t.Stopped,
		ApproveAction: t.ApproveAction, Approve: t.Approve, Deny: t.Refuse,
		ReplyNumber: t.ReplyNumber, ReplySeveral: t.ReplySeveral, OpenApp: t.OpenApp, AskClosed: t.AskClosed,
	}
}

// channelDirs is where plugins are looked for: the user's own first, then the ones shipped beside the binary.
func channelDirs() []string {
	var dirs []string
	if dir := os.Getenv("TIDE_BG_CHANNELS_DIR"); dir != "" {
		dirs = append(dirs, dir)
	} else if dir := daemonStateDir(); dir != "" {
		dirs = append(dirs, filepath.Join(dir, "channels"))
	}
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Join(filepath.Dir(exe), "channels"))
	}
	return dirs
}
