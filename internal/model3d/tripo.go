package model3d

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Tripo is https://developers.tripo3d.ai, prepaid without a subscription.
// One credit is one US cent.
type Tripo struct {
	Base  string        // default https://openapi.tripo3d.ai/v3
	Retry time.Duration // first pause before a request is repeated, default 2s
}

// tripoModel is the version to order. Old ones are switched off after a year
// or so (code 2015).
const tripoModel = "v3.5-20261108"

const (
	tripoNoCredit = 2010
	tripoTries    = 4
)

var tripoHTTP = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
	TLSHandshakeTimeout:   15 * time.Second,
	ResponseHeaderTimeout: 90 * time.Second,
	IdleConnTimeout:       time.Minute,
	ForceAttemptHTTP2:     true,
}}

func (t Tripo) Name() string { return "Tripo" }

func (t Tripo) base() string {
	if t.Base != "" {
		return t.Base
	}
	return "https://openapi.tripo3d.ai/v3"
}

// tripoQuality are the fields of an order and what it costs with textures.
var tripoQuality = map[string]struct {
	texture, geometry string
	cents             int
}{
	"standard": {"standard", "standard", 40},
	"high":     {"detailed", "detailed", 65},
	"max":      {"extreme", "detailed", 75},
}

func (t Tripo) Cents(o Order) int { return tripoQuality[o.Quality].cents }

func (t Tripo) Start(ctx context.Context, key string, o Order) (string, error) {
	tokens := make([]string, len(o.Pictures))
	for i, p := range o.Pictures {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, err := mw.CreateFormFile("file", p.Side+p.Ext)
		if err != nil {
			return "", err
		}
		fw.Write(p.Data)
		mw.Close()
		var out struct {
			Token string `json:"file_token"`
		}
		if err := t.call(ctx, key, "POST", "/files", mw.FormDataContentType(), body.Bytes(), true, &out); err != nil {
			return "", err
		}
		if out.Token == "" {
			return "", errors.New("it took the picture without naming it")
		}
		tokens[i] = out.Token
	}
	q := tripoQuality[o.Quality]
	req := map[string]any{
		"model": tripoModel, "texture": true, "pbr": true, "face_limit": o.Faces,
		"texture_quality": q.texture, "geometry_quality": q.geometry,
	}
	path := "/generation/image-to-model"
	if len(tokens) == 1 {
		req["input"] = tokens[0]
	} else {
		path = "/generation/multiview-to-model"
		var in []map[string]string
		for i, p := range o.Pictures {
			in = append(in, map[string]string{p.Side: tokens[i]})
		}
		req["inputs"] = in
	}
	b, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	var out struct {
		Task string `json:"task_id"`
	}
	if err := t.call(ctx, key, "POST", path, "application/json", b, false, &out); err != nil {
		return "", err
	}
	if out.Task == "" {
		return "", fmt.Errorf("%w (it named no task)", ErrUnsure)
	}
	return out.Task, nil
}

func (t Tripo) Task(ctx context.Context, key, task string) (Progress, error) {
	var out struct {
		Status   string `json:"status"`
		Progress int    `json:"progress"`
		Output   struct {
			Model   string `json:"model_url"`
			Preview string `json:"rendered_image_url"`
		} `json:"output"`
		Credits *float64 `json:"credits_consumed"`
		Expired bool     `json:"files_expired"`
		Error   string   `json:"error_message"`
	}
	p := Progress{State: Running, Cents: -1}
	if err := t.call(ctx, key, "GET", "/tasks/"+url.PathEscape(task), "", nil, true, &out); err != nil {
		return p, err
	}
	p.Percent, p.URL, p.PreviewURL = out.Progress, out.Output.Model, out.Output.Preview
	if out.Credits != nil {
		p.Cents = int(math.Ceil(*out.Credits))
	}
	switch out.Status {
	case "success":
		p.State = Done
		if out.Expired || p.URL == "" {
			p.State, p.Message = Lost, "Tripo no longer has the file" // it was paid for
		}
	case "failed", "cancelled", "banned", "expired":
		p.State, p.Message = Failed, strings.TrimSpace("Tripo ended it as "+out.Status+". "+out.Error)
	}
	return p, nil
}

func (t Tripo) Balance(ctx context.Context, key string) (int, error) {
	var out struct {
		Balance float64 `json:"balance"`
	}
	err := t.call(ctx, key, "GET", "/account/balance", "", nil, true, &out)
	return int(out.Balance), err
}

// call sends a request and decodes data of the answer. One that may be sent
// twice is, when the service does not answer; any is when it was certainly
// not taken.
func (t Tripo) call(ctx context.Context, key, method, path, contentType string, body []byte, twice bool, out any) error {
	pause := t.Retry
	if pause <= 0 {
		pause = 2 * time.Second
	}
	for try := 1; ; try++ {
		again, err := t.once(ctx, key, method, path, contentType, body, out)
		if err == nil || try == tripoTries || !again && !(twice && errors.Is(err, ErrUnsure)) {
			if twice && errors.Is(err, ErrUnsure) {
				return errors.New(strings.TrimPrefix(err.Error(), ErrUnsure.Error()+": ")) // nothing was ordered with it
			}
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(pause):
			pause *= 2
		}
	}
}

// once reports with an error whether the request was certainly not taken and
// may work later.
func (t Tripo) once(ctx context.Context, key, method, path, contentType string, body []byte, out any) (again bool, err error) {
	req, err := http.NewRequestWithContext(ctx, method, t.base()+path, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := tripoHTTP.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return true, fmt.Errorf("it cannot be reached: %v", op)
		}
		return false, fmt.Errorf("%w: %v", ErrUnsure, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrUnsure, err)
	}
	var env struct {
		Code       int             `json:"code"`
		Data       json.RawMessage `json:"data"`
		Message    string          `json:"message"`
		Suggestion string          `json:"suggestion"`
	}
	jerr := json.Unmarshal(b, &env)
	said := strings.TrimSpace(strings.Join(strings.Fields(env.Message+" "+env.Suggestion), " "))
	if r := []rune(said); len(r) > 400 {
		said = string(r[:400]) + "…"
	}
	if said == "" {
		said = resp.Status
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return true, fmt.Errorf("%w for now: %s", ErrRefused, said)
	case jerr == nil && env.Code == tripoNoCredit, resp.StatusCode == http.StatusPaymentRequired:
		return false, fmt.Errorf("%w: its prepaid credit is used up (%s)", ErrRefused, said)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return false, fmt.Errorf("%w: %s", ErrBadKey, said)
	case resp.StatusCode >= 500:
		return false, fmt.Errorf("%w: %s", ErrUnsure, said)
	case resp.StatusCode/100 != 2 || jerr == nil && env.Code != 0:
		return false, fmt.Errorf("%w: %s", ErrRefused, said)
	case jerr != nil:
		return false, fmt.Errorf("%w: %v", ErrUnsure, jerr)
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return false, fmt.Errorf("%w: %v", ErrUnsure, err)
	}
	return false, nil
}

// Fetch downloads a file of a task. The key does not go along.
func (t Tripo) Fetch(ctx context.Context, address string) (io.ReadCloser, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" && (t.Base == "" || !strings.HasPrefix(address, t.Base)) {
		return nil, errors.New("it named a file that is not at an https address")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := tripoHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("the file could not be fetched: %s", resp.Status)
	}
	return resp.Body, nil
}
