package accounts

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The owner sees a CalDAV account as its user and server, an email
// username whole; an ICS feed by its hash prefix.
func TestAOHAccountKeyDisplay(t *testing.T) {
	assert.Equal(t, "calendar bob@example.com on dav.example.com",
		display("calendar:caldav:bob%40example.com@https://dav.example.com/dav/bob@example.com"))
	assert.Equal(t, "calendar a on dav.example.com", display("calendar:caldav:a@https://dav.example.com"))
	assert.Equal(t, "calendar feed 0123abcd", display("calendar:ics:0123abcdef"))
}
