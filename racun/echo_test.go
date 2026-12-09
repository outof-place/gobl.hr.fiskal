package racun

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/beevik/etree"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// echoAnswer is an echo answer as the spec shows it (§9.30), with text.
func echoAnswer(text string) []byte {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(text)) //nolint:errcheck
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>` +
		`<soap:Envelope xmlns:soap="` + NamespaceSOAP + `"><soap:Body>` +
		`<tns:EchoResponse xmlns:tns="` + NamespaceF73 + `">` + b.String() + `</tns:EchoResponse>` +
		`</soap:Body></soap:Envelope>`)
}

// echoClient is a sandbox client whose HTTP client answers with answer, and
// keeps the last request and its body.
func echoClient(t *testing.T, status int, answer func(text string) []byte) (*Client, *http.Request, *[]byte) {
	t.Helper()
	got := new(http.Request)
	body := new([]byte)
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		*got = *r
		data, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		*body = data
		doc := etree.NewDocument()
		if err := doc.ReadFromBytes(data); err != nil {
			return nil, err
		}
		el := doc.FindElement("//EchoRequest")
		if el == nil {
			return nil, errors.New("no EchoRequest")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(answer(el.Text()))), Request: r}, nil
	})}
	c, err := New(&Config{Environment: EnvironmentSandbox, Certificate: testCertificate(t), HTTPClient: hc})
	require.NoError(t, err)
	return c, got, body
}

func TestEcho(t *testing.T) {
	t.Run("sends the text and returns CIS's answer", func(t *testing.T) {
		c, got, body := echoClient(t, http.StatusOK, echoAnswer)
		answer, err := c.Echo(context.Background(), "proizvoljan tekst")
		require.NoError(t, err)
		assert.Equal(t, "proizvoljan tekst", answer)
		assert.Equal(t, http.MethodPost, got.Method)
		assert.Equal(t, endpoints[EnvironmentSandbox], got.URL.String())
		// The echo operation's SOAP action in the service's WSDL.
		assert.Equal(t, "http://e-porezna.porezna-uprava.hr/fiskalizacija/2012/services/FiskalizacijaService/echo", got.Header.Get("SOAPAction"))
		assert.Equal(t, "text/xml; charset=utf-8", got.Header.Get("Content-Type"))
		assert.Equal(t, `<?xml version="1.0" encoding="UTF-8"?>`+
			`<soapenv:Envelope xmlns:soapenv="`+NamespaceSOAP+`"><soapenv:Body>`+
			`<EchoRequest xmlns="`+NamespaceF73+`">proizvoljan tekst</EchoRequest>`+
			`</soapenv:Body></soapenv:Envelope>`, string(*body))
	})

	t.Run("escapes the text", func(t *testing.T) {
		c, _, body := echoClient(t, http.StatusOK, echoAnswer)
		answer, err := c.Echo(context.Background(), `a < b & "c"`)
		require.NoError(t, err)
		assert.Equal(t, `a < b & "c"`, answer)
		assert.Contains(t, string(*body), `a &lt; b &amp; &#34;c&#34;`)
	})

	t.Run("an answer in the form the schema gives", func(t *testing.T) {
		c, _, _ := echoClient(t, http.StatusOK, func(text string) []byte {
			return echoAnswer("Request: '" + text + "'. Response: '2026-12-09T10:15:30.123+0100'")
		})
		answer, err := c.Echo(context.Background(), "ping")
		require.NoError(t, err)
		assert.Equal(t, "Request: 'ping'. Response: '2026-12-09T10:15:30.123+0100'", answer)
	})

	t.Run("no text", func(t *testing.T) {
		c, _, _ := echoClient(t, http.StatusOK, echoAnswer)
		_, err := c.Echo(context.Background(), " ")
		assert.EqualError(t, err, "no text to echo")
	})

	for _, tt := range []struct {
		name   string
		status int
		answer func(string) []byte
		err    error
		msg    string
	}{
		{"an answer that does not repeat the text", http.StatusOK,
			func(string) []byte { return echoAnswer("something else") }, ErrProtocol, "does not repeat"},
		{"another message", http.StatusOK,
			func(string) []byte { return envelop([]byte(answer(""))) }, ErrProtocol, "unexpected answer message RacunOdgovor"},
		{"a server fault", http.StatusInternalServerError,
			func(string) []byte {
				return envelop([]byte(`<soapenv:Fault><faultcode>soapenv:Server</faultcode><faultstring>down</faultstring></soapenv:Fault>`))
			}, ErrServer, "down"},
		{"an HTTP error without SOAP", http.StatusBadGateway,
			func(string) []byte { return []byte("<html>Bad Gateway</html>") }, ErrConnection, "502"},
		{"a redirect", http.StatusTemporaryRedirect,
			func(string) []byte { return nil }, ErrConnection, "redirect"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, _, _ := echoClient(t, tt.status, tt.answer)
			answer, err := c.Echo(context.Background(), "ping")
			require.ErrorIs(t, err, tt.err)
			assert.ErrorContains(t, err, tt.msg)
			assert.Empty(t, answer)
		})
	}

	t.Run("the answer is read from its body, not a prefix", func(t *testing.T) {
		c, _, _ := echoClient(t, http.StatusOK, func(text string) []byte {
			return []byte(strings.Replace(string(echoAnswer(text)), "<soap:Body>", "<soap:Body><x/>", 1))
		})
		_, err := c.Echo(context.Background(), "ping")
		require.ErrorIs(t, err, ErrProtocol)
	})
}
