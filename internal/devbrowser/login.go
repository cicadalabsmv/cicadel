package devbrowser

import (
	"context"
	"crypto/sha256"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func (p *page) setCookie(c http.Cookie) error {
	var result struct{ Success bool }
	if err := p.call("Network.setCookie", params{"url": p.origin + "/", "name": c.Name, "value": c.Value, "path": c.Path, "httpOnly": true, "secure": c.Secure}, &result); err != nil {
		return err
	}
	if !result.Success {
		return errors.New("Chrome refused the session cookie")
	}
	return nil
}

// Read the rendered form (including hidden CSRF inputs) in Chrome. Submit the
// password directly to the same origin without exposing it to page scripts,
// redirects, system proxies, browser diagnostics or the command line.
func (b *Pool) login(p *page, r Request) error {
	path := r.LoginPath
	if path == "" {
		path = "/accounts/login"
	}
	key := sha256.Sum256([]byte(p.origin + "\x00" + path + "\x00" + r.LoginEmail + "\x00" + r.Password))
	c, ok := b.sessions[key]
	if !ok || !c.Expires.After(time.Now()) {
		c = http.Cookie{}
		delete(b.sessions, key)
		if err := p.navigate(path); err != nil {
			return err
		}
		var form struct {
			Action, Username, Password string
			Hidden                     [][2]string
		}
		if err := p.eval(`(()=>{const pass=document.querySelector('form input[type=password]'),f=pass.form;
 if(f.method!=='post')throw Error();
 return {action:f.action,username:f.querySelector('input[name=username],input[name=email],input[type=email]').name,password:pass.name,
 hidden:Array.from(f.querySelectorAll('input[type=hidden][name]'),e=>[e.name,e.value])}})()`, &form); err != nil {
			return errors.New("expected a POST login form with username/email and password")
		}
		if !p.allow(form.Action, true) || form.Username == "" || form.Password == "" {
			return errors.New("invalid login form or origin")
		}
		fields := url.Values{}
		for _, pair := range form.Hidden {
			fields.Add(pair[0], pair[1])
		}
		fields.Set(form.Username, r.LoginEmail)
		fields.Set(form.Password, r.Password)
		req, err := http.NewRequestWithContext(p.ctx, "POST", form.Action, strings.NewReader(fields.Encode()))
		if err != nil {
			return err
		}
		req.Header.Set("Origin", p.origin)
		req.Header.Set("Referer", p.origin+path)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		var jar struct {
			Cookies []struct{ Name, Value string }
		}
		if err = p.call("Network.getCookies", params{"urls": []string{form.Action}}, &jar); err != nil {
			return err
		}
		for _, v := range jar.Cookies {
			req.AddCookie(&http.Cookie{Name: v.Name, Value: v.Value})
		}
		tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return (policy{origin: p.origin}).dial(ctx, req.URL.Scheme, addr)
		}}
		res, err := tr.RoundTrip(req)
		if err != nil {
			return errors.New("login request failed")
		}
		defer res.Body.Close()
		if res.StatusCode != 302 && res.StatusCode != 303 {
			return errors.New("login did not redirect after submission")
		}
		for _, v := range res.Cookies() {
			if v.HttpOnly && v.Value != "" && v.MaxAge >= 0 {
				c = *v
				if c.Path == "" {
					c.Path = "/"
				}
				until := time.Now().Add(15 * time.Minute)
				if c.MaxAge > 0 && c.MaxAge < 900 {
					until = time.Now().Add(time.Duration(c.MaxAge) * time.Second)
				}
				if c.Expires.IsZero() || c.Expires.After(until) {
					c.Expires = until
				}
				if b.sessions == nil || len(b.sessions) >= 32 {
					b.sessions = map[[32]byte]http.Cookie{}
				}
				b.sessions[key] = c
				break
			}
		}
		if c.Name == "" {
			return errors.New("login did not issue an HttpOnly cookie")
		}
	}
	return p.setCookie(c)
}
