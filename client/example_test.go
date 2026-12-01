package client_test

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/client"
)

// A Client sends one SMTP command per method. Most programs use the mailer
// package instead, it handles TLS, AUTH, recipient limits and reconnects.
func ExampleClient() {
	// Without pipelining every command returns its reply, see
	// ExampleClient_pipelining for the default.
	c := client.New(client.WithEnablePIPELINING(false))

	// Dial connects, reads the greeting and sends EHLO.
	if err := c.Dial(context.Background(), "mail.example.com:25"); err != nil {
		log.Fatal(err)
	}
	defer func() { _ = c.Quit() }()

	status, err := sendMail(c)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(status.Text()) // e.g. "OK: queued as 1234"
}

// sendMail sends a mail with c, without pipelining.
func sendMail(c *client.Client) (*deltasmtp.Status, error) {
	if err := c.Mail("sender@example.org", nil); err != nil {
		return nil, err
	}
	// A rejected recipient is a *deltasmtp.StatusError, the connection stays usable.
	if err := c.Rcpt("recipient@example.net", nil); err != nil {
		return nil, fmt.Errorf("rejected with %d: %w", deltasmtp.StatusCode(err), err)
	}

	// Content uses BDAT if the server supports CHUNKING, DATA otherwise.
	w, err := c.Content(0)
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprint(w, "Subject: Hello\r\n\r\nThis is the email body.\r\n"); err != nil {
		return nil, err
	}
	return w.CloseWithResponse()
}

// With pipelining, enabled by default, Mail, Rcpt and Content only send their
// command if the server supports PIPELINING (RFC 2920). Content returns
// ErrContentPending, the replies are read in order with the …Response methods.
func ExampleClient_pipelining() {
	c := client.New()
	if err := c.Dial(context.Background(), "mail.example.com:25"); err != nil {
		log.Fatal(err)
	}
	// With pipelining Quit only sends QUIT, QuitResponse reads the reply and
	// closes the connection.
	defer func() {
		if c.Quit() == nil && c.PipeliningActive() {
			_ = c.QuitResponse()
		}
	}()

	status, err := sendMailPipelined(c)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(status.Text())
}

// sendMailPipelined sends a mail with c, pipelined if the server supports it.
func sendMailPipelined(c *client.Client) (*deltasmtp.Status, error) {
	if err := c.Mail("sender@example.org", nil); err != nil {
		return nil, err
	}
	if err := c.Rcpt("recipient@example.net", nil); err != nil {
		return nil, err
	}
	w, err := c.Content(0)
	if errors.Is(err, client.ErrContentPending) {
		w, err = contentResponse(c)
	}
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprint(w, "Subject: Hello\r\n\r\nThis is the email body.\r\n"); err != nil {
		return nil, err
	}
	return w.CloseWithResponse()
}

// contentResponse reads the replies to the pipelined MAIL and RCPT and returns
// the writer of the message. After a rejection the remaining replies are read
// with ClearResponses, the connection stays usable for the next transaction
// (after Reset).
func contentResponse(c *client.Client) (*client.ContentCloser, error) {
	if err := c.MailResponse(); err != nil {
		return nil, errors.Join(err, c.ClearResponses())
	}
	if err := c.RcptResponse(); err != nil {
		return nil, errors.Join(err, c.ClearResponses())
	}
	return c.ContentResponse(0)
}
