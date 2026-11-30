package mailer_test

import (
	"context"
	"fmt"
	"log"

	"github.com/uponusolutions/deltasmtp/mailer"
	"github.com/uponusolutions/go-sasl"
)

// Submission to a relay: STARTTLS is required by default, the credentials are
// only sent over the encrypted connection. The Mailer keeps the connection
// open for further mails.
func ExampleMailer_Send() {
	m := mailer.New(
		mailer.WithServerAddresses("smtp.example.com:587"),
		mailer.WithSASLClient(sasl.NewPlainClient("", "user@example.com", "password")),
	)
	defer func() { _ = m.Disconnect() }()

	msg := "To: recipient@example.net\r\nSubject: Hello\r\n\r\nThis is the email body.\r\n"
	report, err := m.Send(context.Background(), "sender@example.org", []string{"recipient@example.net"}, msg)
	if err != nil {
		log.Fatal(err)
	}
	for _, f := range report.Failures {
		fmt.Printf("failed %v (retry: %v): %v\n", f.Rcpts, f.Temporary(), f.Error)
	}
}

// Direct delivery to the MX servers of the recipients, every server gets its
// own connection. Mail servers use opportunistic TLS among each other.
func ExampleSend() {
	report, err := mailer.Send(context.Background(), "sender@example.org",
		[]string{"bob@example.net", "carol@example.com"},
		"Subject: Hello\r\n\r\nThis is the email body.\r\n",
		mailer.WithSecurity(mailer.SecurityPreferStartTLS))
	if err != nil {
		// only failed MX lookups, the other recipients were sent anyway
		log.Println("mx lookup:", err)
	}
	for _, r := range report.Responses {
		fmt.Printf("accepted %v: %s\n", r.Rcpts, r.Status.Text())
	}
	for _, f := range report.Failures {
		fmt.Printf("failed %v (retry: %v): %v\n", f.Rcpts, f.Temporary(), f.Error)
	}
}
