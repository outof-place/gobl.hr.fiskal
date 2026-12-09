package racun

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/invopop/gobl.hr.fiskal/ca"
)

// fixedClock is a Clock stopped at one moment.
type fixedClock time.Time

func (c fixedClock) Now() time.Time { return time.Time(c) }

// setClock is a Clock a test moves.
type setClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *setClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *setClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

// The Client reads the time only from its clock: the certificate is
// checked, a request is sent and CIS's answer is checked at the clock's
// time.
func TestConfigClock(t *testing.T) {
	cert := testCertificate(t)

	t.Run("New checks the certificate at the clock", func(t *testing.T) {
		_, err := New(&Config{Environment: EnvironmentSandbox, Certificate: cert, Clock: fixedClock(cert.Cert.NotAfter.Add(time.Minute))})
		assert.ErrorContains(t, err, "signing certificate: the certificate expired at")
	})

	t.Run("NewRequest sends at the clock's time in Croatia", func(t *testing.T) {
		at := time.Date(2026, 11, 6, 12, 58, 10, 0, time.UTC)
		c, err := New(&Config{Environment: EnvironmentSandbox, Certificate: cert, Clock: fixedClock(at)})
		require.NoError(t, err)
		inv := testRequest().Invoice
		req := c.NewRequest(inv)
		assert.Equal(t, InvoiceRequestID, req.ID)
		assert.Same(t, inv, req.Invoice)
		assert.Equal(t, "06.11.2026T13:58:10", req.Header.SentAt)
		assert.NotEqual(t, req.Header.MessageID, c.NewRequest(inv).Header.MessageID, "every request gets a new message ID")
	})

	t.Run("SignInvoice checks the certificate at the clock", func(t *testing.T) {
		clock := &setClock{at: time.Now()}
		c, err := New(&Config{Environment: EnvironmentSandbox, Certificate: cert, Clock: clock})
		require.NoError(t, err)
		_, err = c.SignInvoice(testRequest())
		require.NoError(t, err)
		clock.set(cert.Cert.NotAfter.Add(time.Minute))
		_, err = c.SignInvoice(testRequest())
		assert.ErrorContains(t, err, "the certificate expired at")
	})

	t.Run("the answer's certificate is checked at the clock", func(t *testing.T) {
		accepted := readTestdata(t, "testdata/cistest/accepted-answer.xml")
		for _, tt := range []struct {
			name string
			at   time.Time
			ok   bool
		}{
			{"when CIS answered", acceptedCassette(t).SentAt, true},
			{"after it expired", time.Date(2028, 7, 7, 0, 0, 0, 0, time.UTC), false},
		} {
			t.Run(tt.name, func(t *testing.T) {
				clock := &setClock{at: acceptedCassette(t).SentAt}
				c, err := New(&Config{Environment: EnvironmentSandbox, Certificate: cert, Clock: clock})
				require.NoError(t, err)
				clock.set(tt.at)
				_, err = c.readInvoiceAnswer(200, accepted)
				if tt.ok {
					assert.NoError(t, err)
					return
				}
				assert.ErrorIs(t, err, ErrSignature)
				assert.ErrorContains(t, err, "not trusted")
			})
		}
	})
}

// The Client sends with the HTTP client of its configuration, and keeps the
// guarantees it gives without one: no redirect is followed, and a transport
// it sets up trusts the FINA chain of its environment only.
func TestConfigHTTPClient(t *testing.T) {
	cert := testCertificate(t)
	accepted := readTestdata(t, "testdata/cistest/accepted-answer.xml")
	sentAt := fixedClock(acceptedCassette(t).SentAt)

	t.Run("sends through the HTTP client's transport", func(t *testing.T) {
		var calls int
		hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			assert.Equal(t, endpoints[EnvironmentSandbox], r.URL.String())
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(accepted)), Request: r}, nil
		})}
		c, err := New(&Config{Environment: EnvironmentSandbox, Certificate: cert, HTTPClient: hc, Clock: sentAt})
		require.NoError(t, err)
		res, err := c.SendInvoice(context.Background(), envelop([]byte("<x/>")))
		require.NoError(t, err)
		assert.Equal(t, acceptedCassette(t).JIR, res.JIR)
		assert.Equal(t, 1, calls)
	})

	t.Run("keeps the HTTP client's timeout and trusts the FINA chain", func(t *testing.T) {
		hc := &http.Client{Timeout: 5 * time.Second}
		c, err := New(&Config{Environment: EnvironmentLive, Certificate: cert, HTTPClient: hc})
		require.NoError(t, err)
		assert.Equal(t, 5*time.Second, c.conn.Timeout)
		tr, ok := c.conn.Transport.(*http.Transport)
		require.True(t, ok)
		assert.True(t, tr.TLSClientConfig.RootCAs.Equal(ca.Production()), "live trusts FINA's production chain only")
		assert.Nil(t, hc.Transport, "the caller's client is not changed")
	})

	t.Run("an http.Transport of its own trusts the FINA chain", func(t *testing.T) {
		own := &http.Transport{MaxIdleConns: 7, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS10}} //nolint:gosec
		c, err := New(&Config{Environment: EnvironmentSandbox, Certificate: cert, HTTPClient: &http.Client{Transport: own}})
		require.NoError(t, err)
		tr, ok := c.conn.Transport.(*http.Transport)
		require.True(t, ok)
		assert.NotSame(t, own, tr)
		assert.Equal(t, 7, tr.MaxIdleConns, "the rest of the transport is kept")
		assert.True(t, tr.TLSClientConfig.RootCAs.Equal(ca.Demo()), "the sandbox trusts FINA's demo chain only")
		assert.Equal(t, uint16(tls.VersionTLS12), tr.TLSClientConfig.MinVersion)
		assert.Nil(t, own.TLSClientConfig.RootCAs, "the caller's transport is not changed")
	})

	t.Run("never follows a redirect, whatever the HTTP client says", func(t *testing.T) {
		var calls int
		follow := func(*http.Request, []*http.Request) error { return nil }
		hc := &http.Client{
			CheckRedirect: follow,
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls > 1 {
					return nil, errors.New("the redirect was followed")
				}
				return &http.Response{
					StatusCode: http.StatusTemporaryRedirect,
					Header:     http.Header{"Location": {"https://elsewhere.example/"}},
					Body:       io.NopCloser(bytes.NewReader(nil)),
					Request:    r,
				}, nil
			}),
		}
		c, err := New(&Config{Environment: EnvironmentSandbox, Certificate: cert, HTTPClient: hc})
		require.NoError(t, err)
		_, err = c.SendInvoice(context.Background(), envelop([]byte("<x/>")))
		require.ErrorIs(t, err, ErrConnection)
		assert.Equal(t, 1, calls)
		assert.NotNil(t, hc.CheckRedirect, "the caller's client is not changed")
	})
}
