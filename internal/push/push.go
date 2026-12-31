package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// pushHost accepts only the push services of the major browsers, so that a
// subscription cannot make this program call any other address.
func pushHost(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host != u.Hostname() || u.Fragment != "" || u.Path == "" || len(endpoint) > 2048 {
		return errors.New("not a push address")
	}
	h := strings.ToLower(u.Hostname())
	if h == "fcm.googleapis.com" || h == "updates.push.services.mozilla.com" ||
		strings.HasSuffix(h, ".push.apple.com") || strings.HasSuffix(h, ".notify.windows.com") {
		return nil
	}
	return errors.New("unknown push service")
}

// pushService is the host of a subscription address, whose path is a secret.
func pushService(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "unknown push service"
	}
	return u.Hostname()
}

// vapid signs the short token that proves to a push service that this program
// owns the subscription.
func vapid(key *ecdsa.PrivateKey, endpoint string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(map[string]any{
		"aud": u.Scheme + "://" + u.Host,
		"exp": now.Add(12 * time.Hour).Unix(),
		"sub": "https://github.com/avivsinai/agent-message-queue",
	})
	if err != nil {
		return "", err
	}
	b64 := base64.RawURLEncoding.EncodeToString
	head := b64([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64(claims)
	sum := sha256.Sum256([]byte(head))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return head + "." + b64(sig), nil
}

func pushClient() *http.Client {
	return &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// send delivers one empty push. gone means that the browser unsubscribed.
func (s *Store) send(ctx context.Context, client *http.Client, endpoint string) (gone bool, err error) {
	if err := pushHost(endpoint); err != nil {
		return false, err
	}
	token, err := vapid(s.key, endpoint, time.Now())
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, http.NoBody)
	if err != nil {
		return false, errors.New("bad push address")
	}
	req.Header.Set("Authorization", "vapid t="+token+", k="+s.publicKey())
	req.Header.Set("TTL", "43200")
	req.Header.Set("Urgency", "high")
	req.Header.Set("Topic", "amq") // a device that was off gets one, not ten
	resp, err := client.Do(req)
	if err != nil {
		return false, errors.New("push request failed")
	}
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return true, nil
	case resp.StatusCode/100 != 2:
		return false, fmt.Errorf("push service returned HTTP %d", resp.StatusCode)
	}
	return false, nil
}

// Test signals the devices in this snapshot without modifying the live store.
func (s *Store) Test(ctx context.Context) error {
	subs := s.snapshot().Subscriptions
	if len(subs) == 0 {
		return errors.New("no subscribed browsers")
	}
	return s.notify(ctx, pushClient(), subs, func(_ string, gone bool, err error) error {
		if gone {
			return errors.New("subscription expired")
		}
		return err
	})
}

// deliver sends the signals that are due and saves each result.
func (s *Store) deliver(ctx context.Context, client *http.Client) error {
	due, err := s.claim(time.Now())
	if err != nil {
		return err
	}
	return s.notify(ctx, client, due, func(endpoint string, gone bool, err error) error {
		if gone {
			return s.subscribe(endpoint, false)
		}
		return s.settle(endpoint, err)
	})
}

// notify sends to all endpoints at the same time and passes each result to
// done. Its error names a browser only by push service and ID.
func (s *Store) notify(ctx context.Context, client *http.Client, endpoints []string, done func(endpoint string, gone bool, err error) error) error {
	var wg sync.WaitGroup
	failures := make([]error, len(endpoints))
	for i, endpoint := range endpoints {
		wg.Go(func() {
			gone, err := s.send(ctx, client, endpoint)
			if err := done(endpoint, gone, err); err != nil {
				failures[i] = fmt.Errorf("browser %s at %s: %w", browserID(endpoint), pushService(endpoint), err)
			}
		})
	}
	wg.Wait()
	return errors.Join(failures...)
}
