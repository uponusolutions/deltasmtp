package deltasmtp

// Success and intermediate replies, shared by all connections. They must not be modified.
var (
	// Noop default return.
	Noop = NewStatusS(250, EnhancedCode{2, 0, 0}, "I have successfully done nothing")
	// Quit is the reply to QUIT.
	Quit = NewStatusS(221, EnhancedCode{2, 0, 0}, "Bye")
	// Reset is the reply to RSET.
	Reset = NewStatusS(250, EnhancedCode{2, 0, 0}, "Session reset")
	// VRFY default return.
	VRFY = NewStatusS(252, EnhancedCode{2, 5, 0}, "Cannot VRFY user, but will accept message")
	// AuthSucceeded is returned if the authentication succeeded.
	AuthSucceeded = NewStatusS(235, EnhancedCode{2, 0, 0}, "Authentication succeeded")
	// StartTLS is returned before the TLS handshake of STARTTLS.
	StartTLS = NewStatusS(220, EnhancedCode{2, 0, 0}, "Ready to start TLS")
	// BDATContinue is returned after a BDAT chunk that isn't the last one.
	BDATContinue = NewStatusS(250, EnhancedCode{2, 0, 0}, "Continue")
	// Queued is returned if a message was accepted without a queue id.
	Queued = NewStatusS(250, EnhancedCode{2, 0, 0}, "OK: queued")
	// StartMailInput is returned if the server is ready to receive the DATA content.
	StartMailInput = NewStatusS(354, NoEnhancedCode, "Go ahead. End your data with <CR><LF>.<CR><LF>")
)
