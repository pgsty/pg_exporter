package study

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
)

// replyCut reads real backend frames. On the second transaction it withholds
// either CommandComplete(COMMIT) or the ReadyForQuery immediately following it.
type replyCut struct {
	src         io.Reader
	frame       *bytes.Reader
	commits     int
	beforeReady bool
	cut         bool
}

func (r *replyCut) Read(dst []byte) (int, error) {
	if r.cut {
		return 0, io.ErrUnexpectedEOF
	}
	if r.frame != nil && r.frame.Len() > 0 {
		return r.frame.Read(dst)
	}
	var header [5]byte
	if _, err := io.ReadFull(r.src, header[:]); err != nil {
		return 0, err
	}
	size := binary.BigEndian.Uint32(header[1:])
	if size < 4 || size > 1<<20 {
		return 0, errors.New("unexpected fixture frame size")
	}
	frame := make([]byte, int(size)+1)
	copy(frame, header[:])
	if _, err := io.ReadFull(r.src, frame[5:]); err != nil {
		return 0, err
	}
	if frame[0] == 'C' && string(frame[5:]) == "COMMIT\x00" {
		r.commits++
		r.cut = !r.beforeReady && r.commits == 2
	}
	if r.beforeReady && r.commits == 2 && frame[0] == 'Z' {
		r.cut = true
	}
	if r.cut {
		return 0, io.ErrUnexpectedEOF
	}
	r.frame = bytes.NewReader(frame)
	return r.frame.Read(dst)
}

func TestEOFBeforeTransactionAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		name        string
		beforeReady bool
	}{{"commit", false}, {"ready", true}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := localConfig(t)
			cfg.BuildFrontend = func(r io.Reader, w io.Writer) *pgproto3.Frontend {
				return pgproto3.NewFrontend(&replyCut{src: r, beforeReady: tc.beforeReady}, w)
			}
			c := connect(t, cfg)
			got, err := runWindow(t.Context(), c, []string{"SELECT 11", "SELECT 22", "SELECT 33"}, 500)
			if err == nil || !c.IsClosed() || len(got) != 1 || len(got[0].values) != 1 || got[0].values[0] != "11" {
				t.Fatalf("outcomes %+v, closed %t, err %v", got, c.IsClosed(), err)
			}
		})
	}
}
