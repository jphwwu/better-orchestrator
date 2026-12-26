package tui

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestAttentionReportsOnlyACompleteTerminalWriteWithinTheReservation(t *testing.T) {
	var output bytes.Buffer
	const sequence = "\x1b]9;Publisher in Release has a question.\x07"
	for _, test := range []struct {
		name     string
		terminal io.Writer
		expires  time.Duration
		report   bool
	}{
		{name: "terminal write", terminal: &output, expires: time.Second, report: true},
		{name: "no terminal", expires: time.Second},
		{name: "failed write", terminal: attentionWriter{err: errors.New("terminal closed")}, expires: time.Second},
		{name: "short write", terminal: attentionWriter{}, expires: time.Second},
		{name: "expired reservation", terminal: &output},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				output.Reset()
				m := model{terminal: test.terminal}
				var reported bool
				_, cmd := m.Update(attentionClaimMessage{
					text: "Publisher in Release has a question.", granted: true, expires: time.Now().Add(test.expires),
					displayed: func() tea.Msg {
						reported = true
						if output.String() != sequence {
							t.Fatalf("display report preceded the OSC write: output %q", output.String())
						}
						return nil
					},
				})
				if reported || (cmd != nil) != test.report {
					t.Fatalf("display report command present = %t, already executed = %t", cmd != nil, reported)
				}
				if cmd != nil {
					cmd()
				}
				if reported != test.report || (!test.report && output.Len() != 0) {
					t.Fatalf("display report sent = %t, terminal output = %q", reported, output.String())
				}
			})
		})
	}
}

type attentionWriter struct{ err error }

func (w attentionWriter) Write([]byte) (int, error) { return 0, w.err }
