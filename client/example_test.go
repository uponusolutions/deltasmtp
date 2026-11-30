package client_test

import (
	"context"
	"fmt"
	"log"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/client"
)

// A Client sends one SMTP command per method. Most programs use the mailer
// package instead, it handles TLS, AUTH, recipient limits and reconnects.
func ExampleClient() {
	c := client.New()

	// Dial connects, reads the greeting and sends EHLO.
	if err := c.Dial(context.Background(), "mail.example.com:25"); err != nil {
		log.Fatal(err)
	}
	defer func() { _ = c.Quit() }()

	if err := c.Mail("sender@example.org", nil); err != nil {
		log.Fatal(err)
	}
	// A rejected recipient is a *deltasmtp.StatusError, the connection stays usable.
	if err := c.Rcpt("recipient@example.net", nil); err != nil {
		log.Fatalf("rejected with %d: %v", deltasmtp.StatusCode(err), err)
	}

	// Content uses BDAT if the server supports CHUNKING, DATA otherwise.
	w, err := c.Content(0)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := fmt.Fprint(w, "Subject: Hello\r\n\r\nThis is the email body.\r\n"); err != nil {
		log.Fatal(err)
	}
	status, err := w.CloseWithResponse()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(status.Text()) // e.g. "OK: queued as 1234"
}
