// SPDX-License-Identifier: Apache-2.0
package domain

import "fmt"

// ChatError is an error response of the chat service.
type ChatError struct {
	// Status is the HTTP status.
	Status int
	// Text is the service's error text, without credentials.
	Text string
}

func (e *ChatError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, e.Text) }
