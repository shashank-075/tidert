package main

import (
	"cmp"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

//go:embed connect.js
var connectScript string

// signup is what Meta's sign-up window gives to the page.
type signup struct {
	Code    string `json:"code"`
	WABA    string `json:"waba_id"`
	PhoneID string `json:"phone_number_id"`
	// InApp says that the number also stays in the WhatsApp Business app, which has already registered it.
	InApp bool `json:"in_app"`
}

func (p *plugin) Connect(ctx context.Context, in channel.ConnectParams) (channel.ConnectResult, error) {
	setting := func(name string) string {
		if v := in.Config[name]; v != nil {
			return strings.TrimSpace(fmt.Sprint(v))
		}
		return ""
	}
	app, config := setting("app_id"), setting("signup_config_id")
	if app == "" || config == "" {
		return channel.ConnectResult{}, channel.Errorf(channel.CodeConfig, "app_id and signup_config_id are required to connect a number with Meta's window")
	}
	version := cmp.Or(setting("api_version"), defaultVersion)
	if !versionForm.MatchString(version) {
		return channel.ConnectResult{}, channel.Errorf(channel.CodeConfig, "api_version must be a version of Meta's Graph API, such as %s", defaultVersion)
	}
	if in.Answer == nil {
		settings, err := json.Marshal(map[string]string{"app": app, "config": config, "version": version})
		if err != nil {
			return channel.ConnectResult{}, err
		}
		return channel.ConnectResult{Page: &channel.ConnectPage{
			Script: "const meta = " + string(settings) + ";\n" + connectScript,
			Hosts:  []string{"https://connect.facebook.net", "https://*.facebook.com", "https://*.facebook.net"},
		}}, nil
	}
	var got signup
	if err := json.Unmarshal(in.Answer, &got); err != nil || got.Code == "" || !isPhone(got.WABA) || got.PhoneID != "" && !isPhone(got.PhoneID) {
		return channel.ConnectResult{}, channel.Errorf(channel.CodeConfig, "Meta's window did not give an account: start again")
	}
	a := &account{id: "connect", phoneID: got.PhoneID, version: version, api: strings.TrimRight(cmp.Or(setting("api_base"), defaultAPIBase), "/") + "/" + version}
	settings, err := a.connect(ctx, got, app, in.Secrets["app_secret"])
	return channel.ConnectResult{Settings: settings}, err
}

// connect exchanges the code for the business's own token, then has Meta post the messages of the number here.
func (a *account) connect(ctx context.Context, got signup, app, secret string) (map[string]any, error) {
	call := func(method, path string, body, out any) error { return a.graph(ctx, method, path, body, out) }
	var given struct {
		AccessToken string `json:"access_token"`
	}
	q := url.Values{"client_id": {app}, "client_secret": {secret}, "code": {got.Code}}
	if err := call(http.MethodGet, "/oauth/access_token?"+q.Encode(), nil, &given); err != nil {
		return nil, err
	}
	if given.AccessToken == "" {
		return nil, channel.Errorf(channel.CodeConfig, "Meta gave no access token: start again")
	}
	a.token = given.AccessToken

	if a.phoneID == "" {
		var numbers struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := call(http.MethodGet, "/"+got.WABA+"/phone_numbers?fields=id&limit=100", nil, &numbers); err != nil {
			return nil, err
		}
		if len(numbers.Data) != 1 {
			return nil, channel.Errorf(channel.CodeConfig, "this WhatsApp account has %d numbers and Meta did not say which one to connect: start again and choose one", len(numbers.Data))
		}
		a.phoneID = numbers.Data[0].ID
	}
	if err := call(http.MethodPost, "/"+got.WABA+"/subscribed_apps", nil, nil); err != nil {
		return nil, err
	}
	settings := map[string]any{"phone_number_id": a.phoneID, "access_token": a.token}
	if got.InApp {
		return settings, nil
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return nil, err
	}
	pin := fmt.Sprintf("%06d", n)
	if err := call(http.MethodPost, "/"+a.phoneID+"/register", map[string]any{"messaging_product": "whatsapp", "pin": pin}, nil); err != nil {
		// A number connected before is registered with a code we do not know, and works.
		var state struct {
			Platform string `json:"platform_type"`
		}
		if call(http.MethodGet, "/"+a.phoneID+"?fields=platform_type", nil, &state) != nil || !strings.EqualFold(state.Platform, "CLOUD_API") {
			return nil, err
		}
		return settings, nil
	}
	settings["pin"] = pin
	return settings, nil
}
