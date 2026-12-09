package racun

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/invopop/gobl.hr.fiskal/ca"
)

// Environment selects which CIS a client talks to.
type Environment string

const (
	// EnvironmentSandbox is the CIS test environment.
	EnvironmentSandbox Environment = "sandbox"
	// EnvironmentLive is the CIS production environment.
	EnvironmentLive Environment = "live"
)

// endpoints are the invoice fiscalization service URLs per environment (§3, §6.1). The
// port is 8449; the B2B eRačun fiscalization service is on 8509.
var endpoints = map[Environment]string{
	EnvironmentSandbox: "https://cistest.apis-it.hr:8449/FiskalizacijaServiceTest",
	EnvironmentLive:    "https://cis.porezna-uprava.hr:8449/FiskalizacijaService",
}

// answerSigners is the common name of the certificate CIS signs its answers
// with, by environment. CIS test's is issued by Fina Demo CA 2020 to
// APIS IT.
var answerSigners = map[Environment]string{
	EnvironmentSandbox: "fiskalcistest",
	EnvironmentLive:    "fiskalcis",
}

// chains is the FINA chain each environment trusts, for CIS's TLS
// certificate and for the certificate it signs answers with. Each
// environment trusts its own chain only: FINA issues demo certificates to
// any developer.
var chains = map[Environment]func() *x509.CertPool{
	EnvironmentSandbox: ca.Demo,
	EnvironmentLive:    ca.Production,
}

// soapActionInvoice is the SOAP action of the invoice operation (racuni)
// in the service's WSDL.
const soapActionInvoice = "http://e-porezna.porezna-uprava.hr/fiskalizacija/2012/services/FiskalizacijaService/racuni"

// maxAnswer is the most of an answer that is read. Answers are a few
// kilobytes.
const maxAnswer = 1 << 20

// timeout bounds a whole call to CIS, from connecting to reading the
// answer. CIS aims to answer within two seconds. A caller that needs less
// gives the call a context with a deadline.
const timeout = 30 * time.Second

// Clock tells the current time.
type Clock interface {
	Now() time.Time
}

// systemClock is the host's clock.
type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// Config prepares a Client for one environment.
type Config struct {
	Environment Environment
	// Certificate is the issuer's FINA fiscalization certificate. It signs
	// every request.
	Certificate *Certificate
	// HTTPClient sends the requests, such as a client with the caller's
	// timeout or instrumented transport. Without one, or without its
	// Transport, the Client uses a transport that trusts the FINA chain of
	// its environment only; an http.Transport of the caller's is copied and
	// made to trust that chain only. Another RoundTripper is used as it
	// is, so it decides which TLS certificates it trusts: build it on an
	// http.Transport with ca.Demo or ca.Production as its roots. The
	// Client never follows a redirect, whatever the HTTP client's
	// CheckRedirect says, and changes nothing in the caller's client.
	HTTPClient *http.Client
	// Clock is the time the Client reads: when it checks the certificate,
	// in New and before it signs, the send time of NewRequest, and when it
	// checks the certificate of CIS's answer. Without one it reads the
	// host's clock.
	Clock Clock
}

// Client sends invoices to one CIS environment.
type Client struct {
	url    string
	signer string
	cert   *Certificate
	roots  *x509.CertPool
	conn   *http.Client
	clock  Clock
}

// New checks the configuration and prepares a client. The certificate must
// have an RSA key that belongs to it and be valid at the clock's time, so
// that a broken or expired one stops a service at start. The client trusts
// the FINA chain of its environment, from package ca, and nothing else,
// unless the configuration's HTTPClient has a RoundTripper of its own.
func New(conf *Config) (*Client, error) {
	if conf == nil {
		return nil, errors.New("no configuration")
	}
	endpoint, ok := endpoints[conf.Environment]
	if !ok {
		return nil, fmt.Errorf("unknown CIS environment %q", conf.Environment)
	}
	clock := conf.Clock
	if clock == nil {
		clock = systemClock{}
	}
	if err := conf.Certificate.check(clock.Now()); err != nil {
		return nil, fmt.Errorf("signing certificate: %w", err)
	}
	// The TLS configuration and the answer check share one pool.
	roots := chains[conf.Environment]()
	return &Client{
		url:    endpoint,
		signer: answerSigners[conf.Environment],
		cert:   conf.Certificate,
		roots:  roots,
		conn:   httpClient(conf.HTTPClient, roots),
		clock:  clock,
	}, nil
}

// httpClient is a copy of the caller's HTTP client, or a new one, that
// never follows a redirect, with a transport that trusts roots only unless
// the caller gave a RoundTripper other than an http.Transport.
func httpClient(caller *http.Client, roots *x509.CertPool) *http.Client {
	conn := new(http.Client)
	if caller != nil {
		*conn = *caller
	}
	switch tr := conn.Transport.(type) {
	case nil:
		conn.Transport = finaTransport(http.DefaultTransport.(*http.Transport), roots)
	case *http.Transport:
		conn.Transport = finaTransport(tr, roots)
	}
	// A redirect is never followed: on a 307 or 308 net/http would post the
	// signed request again to wherever Location points.
	conn.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return conn
}

// finaTransport is a copy of base that trusts roots only.
func finaTransport(base *http.Transport, roots *x509.CertPool) *http.Transport {
	tr := base.Clone()
	// CIS uses one-way TLS (spec v2.7, §3.2): only the server shows a
	// certificate. The company's certificate signs the request and the ZKI;
	// it is not a TLS client certificate.
	tr.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	return tr
}

// URL returns the CIS endpoint the client talks to.
func (c *Client) URL() string {
	return c.url
}

// Fiscalize signs an invoice request and sends it, for callers that keep no
// record of what they sent. It also checks that the answer is for this
// request. See SignInvoice and SendInvoice.
func (c *Client) Fiscalize(ctx context.Context, req *InvoiceRequest) (*InvoiceResponse, error) {
	envelope, err := c.SignInvoice(req)
	if err != nil {
		return nil, err
	}
	res, err := c.SendInvoice(ctx, envelope)
	// Sign requires the request's message ID and the answer is only
	// returned with one, so the check never skips. An answer to another
	// message is not returned: its JIR is another invoice's.
	if res != nil && res.Header.MessageID != req.Header.MessageID {
		return nil, ErrSignature.WithRequestWritten(true).WithMessage(fmt.Sprintf(
			"the answer is for message %s, not %s", res.Header.MessageID, req.Header.MessageID))
	}
	return res, err
}

// SignInvoice signs an invoice request and returns the SOAP envelope to
// send. Store it before sending: it is the record of what CIS got, and it
// must be sent exactly as returned, since the signature covers it. An error
// here is a bug or a certificate problem, never something CIS said.
func (c *Client) SignInvoice(req *InvoiceRequest) ([]byte, error) {
	signed, err := sign(c.cert, req, c.clock.Now())
	if err != nil {
		return nil, err
	}
	return envelop(signed), nil
}

// SendInvoice posts an envelope from SignInvoice to CIS and returns its
// answer, after checking the answer's signature. A refusal returns the
// answer, with all its errors, and an ErrCIS. Other errors are ErrServer,
// ErrSignature, ErrProtocol and ErrConnection, with no answer. It does not retry, and it
// does not follow a redirect.
//
// The answer's MessageID should match the request's; Fiscalize checks it.
func (c *Client) SendInvoice(ctx context.Context, envelope []byte) (*InvoiceResponse, error) {
	status, data, err := c.post(ctx, soapActionInvoice, envelope)
	if err != nil {
		return nil, err
	}
	return c.readInvoiceAnswer(status, data)
}

// post sends a SOAP envelope and returns the HTTP status and body of the
// answer.
func (c *Client) post(ctx context.Context, action string, envelope []byte) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// The write happens on the transport's own goroutine, so the flag is
	// read and written concurrently.
	var written atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				written.Store(true)
			}
		},
	})

	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(envelope))
	if err != nil {
		return 0, nil, connError(err)
	}
	hreq.Header.Set("Content-Type", "text/xml; charset=utf-8")
	hreq.Header.Set("SOAPAction", action)
	hres, err := c.conn.Do(hreq)
	if err != nil {
		return 0, nil, connError(err).WithRequestWritten(written.Load())
	}
	defer hres.Body.Close() //nolint:errcheck

	// The answer's headers arrived, so the request was written even if
	// reading the body fails.
	data, err := io.ReadAll(io.LimitReader(hres.Body, maxAnswer+1))
	if err != nil {
		return 0, nil, connError(err).WithRequestWritten(true)
	}
	if len(data) > maxAnswer {
		return 0, nil, ErrConnection.WithRequestWritten(true).WithMessage(fmt.Sprintf("the answer exceeds %d bytes", maxAnswer))
	}
	return hres.StatusCode, data, nil
}

// connError wraps a transport error, leaving the URL out of the message.
func connError(err error) *Error {
	msg := err.Error()
	var uerr *url.Error
	if errors.As(err, &uerr) {
		msg = uerr.Err.Error()
	}
	return ErrConnection.WithMessage(msg).WithCause(err)
}
