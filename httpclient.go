package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

// Minden kimenő kérés ugyanazt a User-Agentet kapja.
type uaTransport struct {
	base http.RoundTripper
	ua   string
}

func (t uaTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("User-Agent", t.ua)
	return t.base.RoundTrip(r)
}

func newHTTPClient(ua string) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: uaTransport{http.DefaultTransport, ua}}
}

type httpStatusError struct {
	Code int
	URL  string
}

func (e *httpStatusError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Code, e.URL) }

var errNoContent = errors.New("nincs tartalom")

const maxJSONBytes = 20 << 20

// getJSON – GET + JSON dekódolás; nem-200 válasznál httpStatusError, 204-nél errNoContent.
func getJSON(client *http.Client, u string, out any) error {
	resp, err := client.Get(u)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return errNoContent
	}
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return &httpStatusError{Code: resp.StatusCode, URL: u}
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, maxJSONBytes)).Decode(out)
	if errors.Is(err, io.EOF) {
		return errNoContent
	}
	return err
}

// shortError – rövid, kijelzőre való hibaüzenet (a részletek a naplóba mennek).
// errorCode – a hiba fajtája a felületnek (az a saját nyelvén írja ki): timeout, offline, http, bad_response.
func errorCode(err error) string {
	var se *httpStatusError
	var ne net.Error
	var ue *url.Error
	switch {
	case errors.As(err, &se):
		return "http"
	case errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.As(err, &ue):
		return "offline"
	}
	return "bad_response"
}

func shortError(err error) string {
	var se *httpStatusError
	if errors.As(err, &se) {
		return fmt.Sprintf("HTTP %d", se.Code)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "időtúllépés"
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return "nincs kapcsolat az adatforrással"
	}
	return "hibás válasz"
}

func nowSeconds() float64 { return float64(time.Now().UnixNano()) / 1e9 }
