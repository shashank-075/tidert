// Package browserdrv drives a real browser: instances, per-session tabs,
// navigation, actions, and the live view.
//
// Extracted from the web module rather than rewritten. It is the working
// engine — profiles that persist a login, tabs reaped when idle, uploads,
// consent banners — and a second one written from scratch would be a second
// set of bugs. Both the web module and the browser module drive it, so a page
// behaves the same whichever tool opened it.
package browserdrv

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"

	"github.com/tidert/tidert/runtime/internal/application/workdir"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/modules/eventemitter"
	"github.com/tidert/tidert/runtime/internal/platform/safehttp"

	"errors"
	"net/url"

	"github.com/tidert/tidert/runtime/internal/infrastructure/pageview"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

type Engine struct {
	// module names the events this engine emits, so the web module and the
	// browser module do not report each other's activity.
	module string

	mu        sync.Mutex
	instances map[string]*browserInstance
	stop      chan struct{}
}

type browserInstance struct {
	browser *rod.Browser
	profile bool
	tabs    map[string]*sessionTab
}

const (
	tabIdle        = 3 * time.Minute
	profileTabIdle = 20 * time.Minute
	janitorPeriod  = 1 * time.Minute
)

const (
	actionElementWait = 4 * time.Second
	actionTimeout     = 8 * time.Second
)

type sessionTab struct {
	// module is carried here because the live view is emitted from the tab,
	// which has no way back to the engine that owns it.
	module string

	page     *rod.Page
	router   *rod.HijackRouter
	lastUsed time.Time
	profile  bool

	liveMu       sync.Mutex
	url          string
	liveOn       bool
	liveCancel   context.CancelFunc
	liveEmitCtx  context.Context
	liveDeadline time.Time
}

const liveLinger = 30 * time.Second

// The stamping convention belongs to the page model, and both sides must agree
// on it: this file writes the attributes onto the live DOM, pageview reads them
// back. Two definitions of the same string is how they drift apart.
const (
	refAttr     = pageview.RefAttr
	hiddenAttr  = pageview.HiddenAttr
	checkedAttr = pageview.CheckedAttr
)

const annotateJS = `() => {
  if (!window.__dgnSeq) window.__dgnSeq = 0;
  const els = Array.from(document.querySelectorAll('*'));
  const shown = els.map(el => el.getClientRects().length > 0);
  for (let i = 0; i < els.length; i++) {
    const el = els[i];
    if (!el.hasAttribute('` + refAttr + `')) {
      el.setAttribute('` + refAttr + `', 'e' + (++window.__dgnSeq));
    }
    if (shown[i]) el.removeAttribute('` + hiddenAttr + `');
    else el.setAttribute('` + hiddenAttr + `', '1');
    if (el.tagName === 'INPUT' && (el.type === 'radio' || el.type === 'checkbox')) {
      if (el.checked) el.setAttribute('` + checkedAttr + `', '1');
      else el.removeAttribute('` + checkedAttr + `');
    }
  }
  return document.documentElement.outerHTML;
}`

func New(module string) *Engine {
	e := &Engine{module: module, instances: map[string]*browserInstance{}, stop: make(chan struct{})}
	safego.Go("browserdrv.janitor", func() { e.janitor() })
	return e
}

func (e *Engine) janitor() {
	t := time.NewTicker(janitorPeriod)
	defer t.Stop()
	for {
		select {
		case <-e.stop:
			return
		case <-t.C:
			e.Reap(tabIdle)
		}
	}
}

func instanceKeyFor(ctx context.Context, profile bool) (key, user, app string) {
	id, _ := tool.IdentityFromContext(ctx)
	user = firstNonEmpty(id.UserID, "default")
	app = firstNonEmpty(id.AppID, "default")
	if profile {
		return "profile:" + user + "/" + app, user, app
	}
	return "anon:" + user, user, app
}

// browserAlive reports whether a cached browser is still reachable. Chrome can
// die (crash, OOM, headless killed) while we hold a handle, and the CDP socket
// then returns "use of closed network connection" on the next call. A cheap
// GetVersion round-trip detects that before we hand the instance back.
func browserAlive(br *rod.Browser) bool {
	if br == nil {
		return false
	}
	done := make(chan bool, 1)
	go func() {
		defer safego.Recover("browserdrv.browserAlive")
		_, err := proto.BrowserGetVersion{}.Call(br)
		done <- err == nil
	}()
	select {
	case ok := <-done:
		return ok
	case <-time.After(2 * time.Second):
		return false
	}
}

// isConnClosed matches the transport-level errors that mean the browser handle
// is dead and must be rebuilt (not a per-request failure to retry in place).
func isConnClosed(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "use of closed network connection") ||
		strings.Contains(s, "connection refused") ||
		strings.Contains(s, "context canceled") ||
		strings.Contains(s, "websocket: close") ||
		errors.Is(err, net.ErrClosed)
}

// dropInstance tears down a dead cached instance so the next call rebuilds it.
func (e *Engine) dropInstance(key string) {
	inst, ok := e.instances[key]
	if !ok {
		return
	}
	delete(e.instances, key)
	if inst.browser != nil {
		go func() {
			defer safego.Recover("browserdrv.dropInstance")
			_ = rod.Try(func() { inst.browser.MustClose() })
		}()
	}
}

func (e *Engine) ensureInstance(ctx context.Context, profile bool) (*browserInstance, error) {
	key, user, app := instanceKeyFor(ctx, profile)
	if inst, ok := e.instances[key]; ok && inst.browser != nil {
		if browserAlive(inst.browser) {
			return inst, nil
		}
		// Cached browser died — discard it (and its stale tabs) and rebuild.
		e.dropInstance(key)
	}
	var l *launcher.Launcher
	if profile {
		dir, err := profileDir(user, app)
		if err != nil {
			return nil, err
		}
		l = launcherWithProfile(dir)
	} else {
		l = launcherWithDefaults()
	}
	ctrl, err := l.Launch()
	if err != nil {
		if profile {
			return nil, fmt.Errorf("visible browser profile unavailable (needs a desktop display): %w", err)
		}
		return nil, fmt.Errorf("headless browser unavailable: %w", err)
	}
	br := rod.New().ControlURL(ctrl)
	if err := br.Connect(); err != nil {
		return nil, fmt.Errorf("connect browser: %w", err)
	}
	inst := &browserInstance{browser: br, profile: profile, tabs: map[string]*sessionTab{}}
	e.instances[key] = inst
	return inst, nil
}

func (e *Engine) acquireTab(ctx context.Context, sessionKey string, profile, allowPrivate bool, domainOK func(string) error) (*sessionTab, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	inst, err := e.ensureInstance(ctx, profile)
	if err != nil {
		return nil, err
	}
	if t, ok := inst.tabs[sessionKey]; ok && t.page != nil {
		t.lastUsed = time.Now()
		return t, nil
	}
	page, err := inst.browser.Page(proto.TargetCreateTarget{})
	if err != nil && isConnClosed(err) {
		// The browser died between the health check and here — rebuild once.
		key, _, _ := instanceKeyFor(ctx, profile)
		e.dropInstance(key)
		if inst, err = e.ensureInstance(ctx, profile); err != nil {
			return nil, err
		}
		page, err = inst.browser.Page(proto.TargetCreateTarget{})
	}
	if err != nil {
		return nil, fmt.Errorf("open tab: %w", err)
	}
	router := page.HijackRequests()
	router.MustAdd("*", func(h *rod.Hijack) {
		u := h.Request.URL()
		if err := urlSchemeAllowed(u); err != nil {
			h.Response.Fail(proto.NetworkErrorReasonAccessDenied)
			return
		}
		if err := requestAllowed(u.Hostname(), allowPrivate && !safehttp.EgressGuarded(), domainOK); err != nil {
			h.Response.Fail(proto.NetworkErrorReasonAccessDenied)
			return
		}
		h.ContinueRequest(&proto.FetchContinueRequest{})
	})
	safego.Go("browserdrv.Run", func() { router.Run() })

	t := &sessionTab{page: page, router: router, lastUsed: time.Now(), profile: profile, module: e.module}
	inst.tabs[sessionKey] = t
	return t, nil
}

func (e *Engine) HasTab(ctx context.Context, sessionKey string, profile bool) bool {
	_, ok := e.lookupTab(ctx, sessionKey, profile)
	return ok
}

// SetViewport sizes an open tab's screen (CSS pixels), so the page lays out —
// and the live view streams — at the size the person watches it at. A tab not
// open yet is a no-op; the caller applies the size again after opening it.
func (e *Engine) SetViewport(ctx context.Context, sessionKey string, profile bool, width, height int) error {
	if width < 200 || height < 200 {
		return fmt.Errorf("viewport too small")
	}
	t, ok := e.lookupTab(ctx, sessionKey, profile)
	if !ok {
		return nil
	}
	return proto.EmulationSetDeviceMetricsOverride{
		Width:             width,
		Height:            height,
		DeviceScaleFactor: 1,
		Mobile:            width < 600,
	}.Call(t.page)
}

func (e *Engine) lookupTab(ctx context.Context, sessionKey string, profile bool) (*sessionTab, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	key, _, _ := instanceKeyFor(ctx, profile)
	inst, ok := e.instances[key]
	if !ok {
		return nil, false
	}
	t, ok := inst.tabs[sessionKey]
	return t, ok && t.page != nil
}

func profileDir(user, app string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", fmt.Errorf("cannot locate home dir for browser profile: %w", err)
	}
	dir := filepath.Join(home, ".tide", "browser", safeSeg(user), safeSeg(app))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create browser profile dir: %w", err)
	}
	return dir, nil
}

// safeSeg turns a name into one folder name. A name it has to alter gets a
// digest of the original, so two names never share a folder.
func safeSeg(s string) string {
	if s == "" {
		return "default"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.String() != s {
		sum := sha256.Sum256([]byte(s))
		return b.String() + "." + hex.EncodeToString(sum[:8])
	}
	return s
}

// Result is what one navigation or action sequence produced. HTML rather than
// a page model: perceiving it is pageview's job, and keeping that out of here
// is what lets the same engine serve tools that want the model and tools that
// want the markup.
type Result struct {
	HTML     string
	FinalURL string
	Title    string
	Shot     string
}

func (e *Engine) Navigate(ctx context.Context, sessionKey, rawURL string, allowPrivate bool, timeout time.Duration, domainOK func(string) error, shot, live, profile bool) (Result, error) {
	parsed, uerr := normalizeURL(rawURL)
	if uerr != nil {
		return Result{}, uerr
	}
	if err := urlSchemeAllowed(parsed); err != nil {
		return Result{}, err
	}
	if safehttp.EgressGuarded() {
		allowPrivate = false
	}
	if err := requestAllowed(parsed.Hostname(), allowPrivate, domainOK); err != nil {
		return Result{}, err
	}
	t, err := e.acquireTab(ctx, sessionKey, profile, allowPrivate, domainOK)
	if err != nil {
		return Result{}, err
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}

	reload := true
	if info, ierr := t.page.Info(); ierr == nil && info != nil && sameURL(info.URL, rawURL) {
		reload = false
	}
	t.setURL(rawURL)
	if live {
		t.ensureLive(ctx)
	}
	if reload {
		tp := t.page.Timeout(timeout)
		if err := tp.Navigate(rawURL); err != nil {
			return Result{}, fmt.Errorf("navigate: %w", err)
		}
		if err := tp.WaitLoad(); err != nil {
			return Result{}, fmt.Errorf("wait load: %w", err)
		}
		t.dismissConsent()
	}
	_ = t.page.Timeout(actionTimeout).WaitStable(700 * time.Millisecond)
	t.lastUsed = time.Now()
	return e.Read(t, timeout, shot)
}

func sameURL(a, b string) bool {
	na, ea := normalizeURL(a)
	nb, eb := normalizeURL(b)
	if ea != nil || eb != nil {
		return false
	}
	na.Fragment, nb.Fragment = "", ""
	return na.String() == nb.String()
}

func (t *sessionTab) dismissConsent() {
	_, _ = t.page.Timeout(3 * time.Second).Eval(dismissConsentJS)
}

const dismissConsentJS = `() => {
  const RX = /^(accept|accept all|allow all|i agree|agree|got it|ok|tout accepter|j'accepte|accepter|zustimmen|alle akzeptieren|aceptar|accetta)$/i;
  const pick = [];
  for (const sel of ['#onetrust-accept-btn-handler','.fc-cta-consent','[aria-label*="accept" i]','[id*="accept" i]','[class*="accept" i]']) {
    document.querySelectorAll(sel).forEach(e => pick.push(e));
  }
  for (const e of document.querySelectorAll('button,[role="button"],a')) {
    const txt = (e.innerText || e.textContent || '').trim();
    if (txt.length < 24 && RX.test(txt)) pick.push(e);
  }
  for (const e of pick) {
    const r = e.getBoundingClientRect();
    if (r.width > 0 && r.height > 0 && typeof e.click === 'function') { e.click(); return true; }
  }
  return false;
}`

func (e *Engine) Act(ctx context.Context, sessionKey string, actions []pageview.Action, allowPrivate bool, timeout time.Duration, domainOK func(string) error, shot, live, approvedSubmit, profile bool) (Result, error) {
	t, ok := e.lookupTab(ctx, sessionKey, profile)
	if !ok {
		return Result{}, fmt.Errorf("no active page for this session — fetch a url first, then act on it")
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if live {
		t.ensureLive(ctx)
	}
	for i, a := range actions {
		if err := e.applyAction(ctx, t, a, timeout, approvedSubmit); err != nil {
			return Result{}, fmt.Errorf("action %d (%s): %w", i+1, a.Do, err)
		}
	}
	_ = t.page.Timeout(actionTimeout).WaitStable(500 * time.Millisecond)
	if info, err := t.page.Info(); err == nil && info.URL != "" {
		t.setURL(info.URL)
	}
	t.lastUsed = time.Now()
	return e.Read(t, timeout, shot)
}

func (e *Engine) applyAction(ctx context.Context, t *sessionTab, a pageview.Action, timeout time.Duration, approvedSubmit bool) error {
	tp := t.page.Timeout(actionTimeout)
	switch strings.ToLower(strings.TrimSpace(string(a.Do))) {
	case "click":
		el, err := e.elementByRef(tp, a.Ref)
		if err != nil {
			return err
		}
		if !approvedSubmit {
			if err := guardSubmit(el.Timeout(actionTimeout), clickSubmitProbeJS); err != nil {
				return err
			}
		}
		return clickElement(el)
	case "type", "fill":
		el, err := e.elementByRef(tp, a.Ref)
		if err != nil {
			return err
		}
		if err := el.Focus(); err != nil {
			return err
		}
		return el.Input(a.Text)
	case "press":
		if !approvedSubmit && keyName(a.Key) == "enter" {
			if obj, err := tp.Eval(enterSubmitProbeJS); err == nil && obj.Value.Str() == "post" {
				return errSubmitNeedsApproval
			}
		}
		key := keyByName(a.Key)
		return tp.Keyboard.Type(key)
	case "select":
		el, err := e.elementByRef(tp, a.Ref)
		if err != nil {
			return err
		}
		if strings.TrimSpace(a.Text) == "" {
			return fmt.Errorf("select needs text: the visible label of the option to pick")
		}
		return el.Timeout(actionTimeout).Select([]string{a.Text}, true, rod.SelectorTypeText)
	case "check":
		el, err := e.elementByRef(tp, a.Ref)
		if err != nil {
			return err
		}
		obj, err := el.Timeout(actionTimeout).Eval(checkJS)
		if err != nil {
			return err
		}
		if !obj.Value.Bool() {
			return fmt.Errorf("check: no radio/checkbox found at or near ref %q — pass the ref of the option (or its label)", a.Ref)
		}
		return nil
	case "hover":
		el, err := e.elementByRef(tp, a.Ref)
		if err != nil {
			return err
		}
		return el.Timeout(actionTimeout).Hover()
	case "upload":
		return e.uploadFile(ctx, tp, a)
	case "scroll":
		js := "() => window.scrollBy(0, window.innerHeight)"
		switch strings.ToLower(a.To) {
		case "bottom":
			js = "() => window.scrollTo(0, document.body.scrollHeight)"
		case "top":
			js = "() => window.scrollTo(0, 0)"
		}
		_, err := tp.Eval(js)
		return err
	case "wait":
		return e.waitFor(t, t.page.Timeout(timeout), a, timeout)
	default:
		return fmt.Errorf("unknown action %q (use click|type|press|select|check|hover|upload|scroll|wait)", a.Do)
	}
}

const checkJS = `() => {
  let input = null;
  const isBox = el => el && el.tagName === 'INPUT' && (el.type === 'radio' || el.type === 'checkbox');
  if (isBox(this)) input = this;
  else if (this.tagName === 'LABEL' && this.htmlFor) { const t = document.getElementById(this.htmlFor); if (isBox(t)) input = t; }
  if (!input && this.querySelector) input = this.querySelector('input[type=radio],input[type=checkbox]');
  if (!input) {
    const lab = this.closest && this.closest('label');
    if (lab) input = lab.querySelector('input[type=radio],input[type=checkbox]') || (lab.htmlFor ? document.getElementById(lab.htmlFor) : null);
  }
  if (!isBox(input)) return false;
  if (!input.checked) input.click();
  input.dispatchEvent(new Event('input', { bubbles: true }));
  input.dispatchEvent(new Event('change', { bubbles: true }));
  return input.checked === true;
}`

func (e *Engine) uploadFile(ctx context.Context, tp *rod.Page, a pageview.Action) error {
	if strings.TrimSpace(a.Path) == "" {
		return fmt.Errorf("upload needs path: a file inside the session workspace")
	}
	pp, ok := workdir.PathPolicyFromContext(ctx)
	if !ok || !pp.HasWorkdir() {
		return fmt.Errorf("upload unavailable: no session workspace to read files from")
	}
	resolved, err := pp.Enforce(a.Path)
	if err != nil {
		return fmt.Errorf("upload path: %w", err)
	}
	if _, err := os.Stat(resolved); err != nil {
		return fmt.Errorf("upload file not found in workspace: %s", a.Path)
	}
	el, err := e.elementByRef(tp, a.Ref)
	if err != nil {
		return err
	}

	if isFile, _ := el.Eval(`() => this.tagName === 'INPUT' && this.type === 'file'`); isFile == nil || !isFile.Value.Bool() {
		if alt, aerr := tp.Timeout(actionTimeout).Element(`input[type="file"]`); aerr == nil {
			el = alt
		} else {
			return fmt.Errorf("ref %q is not a file input and none was found on the page", a.Ref)
		}
	}
	return el.Timeout(actionTimeout).SetFiles([]string{resolved})
}

var errSubmitNeedsApproval = fmt.Errorf("this action submits a form (method=POST) — an order, an application, a message. This app is not allowed to send one: tell the person exactly what would be submitted and let them press it themselves")

func guardSubmit(el *rod.Element, probeJS string) error {
	obj, err := el.Eval(probeJS)
	if err == nil && obj.Value.Str() == "post" {
		return errSubmitNeedsApproval
	}
	return nil
}

const clickSubmitProbeJS = `() => {
  const t = (this.closest && this.closest('a,button,[role="button"],input,summary,label')) || this;
  const f = t.form || (t.closest && t.closest('form'));
  if (!f) return '';
  const tag = t.tagName, typ = (t.type || '').toLowerCase();
  const submits = (tag === 'BUTTON' && (typ === '' || typ === 'submit')) || (tag === 'INPUT' && (typ === 'submit' || typ === 'image'));
  return submits ? (f.method || 'get').toLowerCase() : '';
}`

const enterSubmitProbeJS = `() => {
  const el = document.activeElement;
  if (!el || el.tagName === 'TEXTAREA') return '';
  const f = el.form || (el.closest && el.closest('form'));
  return f ? (f.method || 'get').toLowerCase() : '';
}`

func keyName(k string) string { return strings.ToLower(strings.TrimSpace(k)) }

func (e *Engine) waitFor(t *sessionTab, tp *rod.Page, a pageview.Action, timeout time.Duration) error {
	switch {
	case a.Ms > 0:
		d := time.Duration(a.Ms) * time.Millisecond
		if d > timeout {
			d = timeout
		}
		time.Sleep(d)
		return nil
	case a.For == "networkidle" || a.For == "":
		return t.page.WaitStable(1 * time.Second)
	default:
		_, err := tp.Element(a.For)
		return err
	}
}

func clickElement(el *rod.Element) error {
	if err := el.Timeout(2*time.Second).Click(proto.InputMouseButtonLeft, 1); err == nil {
		return nil
	}
	_, err := el.Timeout(2 * time.Second).Eval(clickFallbackJS)
	return err
}

const clickFallbackJS = `() => {
  const t = (this.closest && this.closest('a,button,[role="button"],[role="tab"],input,summary,label,[onclick]')) || this;
  if (typeof t.click === 'function') { t.click(); return true; }
  t.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, view: window }));
  return true;
}`

func (e *Engine) elementByRef(tp *rod.Page, ref string) (*rod.Element, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, fmt.Errorf("missing ref")
	}
	sel := "[" + refAttr + "='" + strings.ReplaceAll(ref, "'", "") + "']"
	has, _, err := tp.Timeout(actionElementWait).Has(sel)
	if err != nil || !has {
		return nil, fmt.Errorf("element %q not found on current page (it may have changed — re-fetch to get fresh refs)", ref)
	}
	return tp.Element(sel)
}

func (e *Engine) Read(t *sessionTab, timeout time.Duration, shot bool) (Result, error) {
	tp := t.page.Timeout(timeout)
	obj, err := tp.Eval(annotateJS)
	if err != nil {
		return Result{}, fmt.Errorf("read html: %w", err)
	}
	res := Result{HTML: obj.Value.Str(), FinalURL: t.currentURL()}
	if info, ierr := t.page.Info(); ierr == nil && info != nil {
		res.FinalURL = info.URL
		res.Title = info.Title
	}
	if shot {
		if b, serr := t.page.Timeout(timeout).Screenshot(false, &proto.PageCaptureScreenshot{
			Format:  proto.PageCaptureScreenshotFormatJpeg,
			Quality: intPtr(55),
		}); serr == nil && len(b) > 0 {
			res.Shot = "data:image/jpeg;base64," + base64Std(b)
		}
	}
	return res, nil
}

func (t *sessionTab) setURL(u string) {
	t.liveMu.Lock()
	t.url = u
	t.liveMu.Unlock()
}

func (t *sessionTab) currentURL() string {
	t.liveMu.Lock()
	defer t.liveMu.Unlock()
	return t.url
}

func (t *sessionTab) ensureLive(callCtx context.Context) {
	t.liveMu.Lock()
	t.liveDeadline = time.Now().Add(liveLinger)
	if t.liveOn {
		t.liveMu.Unlock()
		return
	}
	if err := (proto.PageStartScreencast{
		Format:        proto.PageStartScreencastFormatJpeg,
		Quality:       intPtr(75),
		EveryNthFrame: intPtr(2),
		MaxWidth:      intPtr(1440),
		MaxHeight:     intPtr(900),
	}).Call(t.page); err != nil {
		t.liveMu.Unlock()
		return
	}
	emitCtx, cancel := context.WithCancel(context.WithoutCancel(callCtx))
	t.liveOn = true
	t.liveCancel = cancel
	t.liveEmitCtx = emitCtx
	p := t.page
	t.liveMu.Unlock()

	eventemitter.EmitWithModule(emitCtx, t.module, t.module+".browser.live", map[string]any{
		"active": true,
		"url":    t.currentURL(),
	})

	mod := t.module
	safego.Go("browserdrv.screencast", p.Context(emitCtx).EachEvent(func(f *proto.PageScreencastFrame) {

		eventemitter.EmitWithModule(emitCtx, mod, mod+".browser.frame", map[string]any{
			"frame": base64Std(f.Data),
			"url":   t.currentURL(),
		})
		_ = (proto.PageScreencastFrameAck{SessionID: f.SessionID}).Call(p)
	}))
	safego.Go("browserdrv.liveWatch", func() { t.liveWatch() })
}

func (t *sessionTab) liveWatch() {
	tk := time.NewTicker(2 * time.Second)
	defer tk.Stop()
	for range tk.C {
		t.liveMu.Lock()
		on, dl := t.liveOn, t.liveDeadline
		t.liveMu.Unlock()
		if !on {
			return
		}
		if time.Now().After(dl) {
			t.stopLive()
			return
		}
	}
}

func (t *sessionTab) stopLive() {
	t.liveMu.Lock()
	if !t.liveOn {
		t.liveMu.Unlock()
		return
	}
	t.liveOn = false
	cancel := t.liveCancel
	emitCtx := t.liveEmitCtx
	t.liveCancel = nil
	t.liveEmitCtx = nil
	page := t.page
	t.liveMu.Unlock()

	if emitCtx != nil {
		eventemitter.EmitWithModule(emitCtx, t.module, t.module+".browser.live", map[string]any{"active": false})
	}
	if cancel != nil {
		cancel()
	}
	if page != nil {
		_ = (proto.PageStopScreencast{}).Call(page)
	}
}

// Observe re-reads the page already open for this session, without navigating.
//
// The distinction matters: passing a URL to a page you are already on reloads
// it, and a reload throws away everything the agent just did — the form it
// filled, the menu it opened, the scroll position. Re-reading keeps the state
// and only refreshes what we know about it.
func (e *Engine) Observe(ctx context.Context, sessionKey string, profile bool, timeout time.Duration, shot bool) (Result, error) {
	t, ok := e.lookupTab(ctx, sessionKey, profile)
	if !ok {
		return Result{}, errors.New("no page is open in this session — open one first")
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return e.Read(t, timeout, shot)
}

func (e *Engine) CloseTab(ctx context.Context, sessionKey string, profile bool) {
	e.mu.Lock()
	key, _, _ := instanceKeyFor(ctx, profile)
	var t *sessionTab
	if inst, ok := e.instances[key]; ok {
		t = inst.tabs[sessionKey]
		delete(inst.tabs, sessionKey)
	}
	e.mu.Unlock()
	closeTabResources(t)
}

func (e *Engine) Reap(idle time.Duration) bool {
	e.mu.Lock()
	now := time.Now()
	shutdown := false
	for key, inst := range e.instances {
		win := idle
		if inst.profile {
			win = profileTabIdle
		}
		for k, t := range inst.tabs {
			if now.Sub(t.lastUsed) > win {
				delete(inst.tabs, k)
				safego.Go("browserdrv.closeTabResources", func() { closeTabResources(t) })
			}
		}
		if len(inst.tabs) == 0 && inst.browser != nil {
			br := inst.browser
			delete(e.instances, key)
			shutdown = true
			go func() {
				defer safego.Recover("browserdrv.Reap")
				_ = br.Close()
			}()
		}
	}
	e.mu.Unlock()
	return shutdown
}

// Close shuts every browser this engine started. Called when the owning module
// stops; a Chrome left running outlives the daemon that forgot it.
func (e *Engine) Close() {
	e.mu.Lock()
	if e.stop != nil {
		close(e.stop)
		e.stop = nil
	}
	instances := e.instances
	e.instances = map[string]*browserInstance{}
	e.mu.Unlock()
	for _, inst := range instances {
		for _, t := range inst.tabs {
			closeTabResources(t)
		}
		if inst.browser != nil {
			_ = inst.browser.Close()
		}
	}
}

func closeTabResources(t *sessionTab) {
	if t == nil {
		return
	}
	t.stopLive()
	if t.router != nil {
		_ = t.router.Stop()
	}
	if t.page != nil {
		_ = t.page.Close()
	}
}

func urlSchemeAllowed(u *url.URL) error {
	if u == nil {
		return fmt.Errorf("invalid url")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return nil
	case "about", "data", "blob":
		if u.Hostname() == "" && u.Scheme != "file" {
			return nil
		}
	}
	return fmt.Errorf("disallowed browser URL scheme %q", u.Scheme)
}

func requestAllowed(host string, allowPrivate bool, domainOK func(string) error) error {
	if safehttp.EgressGuarded() {
		allowPrivate = false
	}
	if host == "" {
		return nil
	}
	if domainOK != nil {
		if err := domainOK(host); err != nil {
			return err
		}
	}
	if allowPrivate {
		return nil
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		if safehttp.BlockedIP(ip) {
			return fmt.Errorf("blocked address %s", ip)
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(context.Background(), host)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", host, err)
	}
	for _, ipa := range ips {
		if safehttp.BlockedIP(ipa.IP) {
			return fmt.Errorf("%s resolves to forbidden address %s", host, ipa.IP)
		}
	}
	return nil
}

// LooksLikeJSShell reports a page whose HTML is a loader rather than content —
// the moment a plain fetch is not enough and a real browser has to run.
func LooksLikeJSShell(html, visibleText string) bool {
	vt := strings.TrimSpace(visibleText)
	if len(vt) > 400 {
		return false
	}
	lower := strings.ToLower(html)
	mounts := []string{
		`id="root"`, `id="app"`, `id="__next"`, `id="__nuxt"`,
		`data-reactroot`, `ng-version`, `<div id=root`,
	}
	for _, m := range mounts {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return strings.Count(lower, "<script") >= 3 && len(vt) < 200
}

func browserNeedsNoSandbox() bool {
	return os.Geteuid() == 0 || os.Getenv("TIDE_BROWSER_NO_SANDBOX") == "1"
}

func launcherWithDefaults() *launcher.Launcher {
	l := launcher.New().Headless(true).
		Set("disable-gpu").
		Set("disable-dev-shm-usage").
		Set("disable-background-networking").
		Set("mute-audio")
	if browserNeedsNoSandbox() {
		l = l.Set("no-sandbox")
	}
	if bin, ok := launcher.LookPath(); ok {
		l = l.Bin(bin)
	}
	return l
}

func launcherWithProfile(dir string) *launcher.Launcher {
	l := launcher.New().Headless(false).
		Set("disable-dev-shm-usage").
		Set("disable-background-networking").
		Set("mute-audio").
		Set("no-first-run").
		Set("no-default-browser-check").
		Set("user-data-dir", dir)
	if browserNeedsNoSandbox() {
		l = l.Set("no-sandbox")
	}
	if bin, ok := launcher.LookPath(); ok {
		l = l.Bin(bin)
	}
	return l
}

func intPtr(v int) *int { return &v }

func base64Std(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func keyByName(name string) input.Key {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "enter", "return", "":
		return input.Enter
	case "tab":
		return input.Tab
	case "escape", "esc":
		return input.Escape
	case "backspace":
		return input.Backspace
	case "arrowdown", "down":
		return input.ArrowDown
	case "arrowup", "up":
		return input.ArrowUp
	default:
		return input.Enter
	}
}

// ── helpers the engine owns ──────────────────────────────────────────────────

// DefaultTimeout bounds any single browser operation. A page that never
// settles must not hold a session open for ever.
const DefaultTimeout = 30 * time.Second

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// normalizeURL makes a bare host typed by an agent into something a browser can
// open, and refuses what is not a web address.
func normalizeURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("url must not be empty")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, errors.New("url has no host")
	}
	return u, nil
}
