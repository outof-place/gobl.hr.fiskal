package racun

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
)

// soapActionEcho is the SOAP action of the echo operation in the service's
// WSDL.
const soapActionEcho = "http://e-porezna.porezna-uprava.hr/fiskalizacija/2012/services/FiskalizacijaService/echo"

// echoRequest is the message of the echo operation (EchoRequest).
type echoRequest struct {
	XMLName struct{} `xml:"http://www.apis-it.hr/fin/2012/types/f73 EchoRequest"`
	Text    string   `xml:",chardata"`
}

// Echo sends text to CIS's echo operation and returns CIS's answer, which
// repeats it (spec v2.7, §2.4). It tells whether CIS can be reached over
// TLS, with no effect on taxes, such as for a health check before invoices
// are sent. CIS checks no certificate or signature for an echo and does not
// sign its answer, so a successful echo does not mean that CIS would accept
// an invoice.
//
// The errors are those of SendInvoice. An answer that does not repeat the
// text is an ErrProtocol.
func (c *Client) Echo(ctx context.Context, text string) (string, error) {
	want := strings.TrimSpace(text)
	if want == "" {
		return "", errors.New("no text to echo")
	}
	msg, err := xml.Marshal(&echoRequest{Text: text})
	if err != nil {
		return "", fmt.Errorf("marshalling the echo request: %w", err)
	}
	status, data, err := c.post(ctx, soapActionEcho, envelop(msg))
	if err != nil {
		return "", err
	}
	answer, err := readMessage(status, data, "EchoResponse")
	if err != nil {
		return "", err
	}
	// The schema gives the answer as "Request: '<text>'. Response:
	// '<time>'", the spec as the text alone: either holds the text.
	if !strings.Contains(answer.Text(), want) {
		return "", ErrProtocol.WithRequestWritten(true).WithMessage(fmt.Sprintf("the echo answer %q does not repeat the request", snippet([]byte(answer.Text()))))
	}
	return answer.Text(), nil
}
