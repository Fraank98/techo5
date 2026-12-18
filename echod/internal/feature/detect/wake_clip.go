package detect

import (
	"encoding/binary"
	"errors"
	"log/slog"
	"os"
	"syscall"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/lib/safe"
)

// The daemon never creates a recording or a listener. An operator must open
// a private, one-use FIFO in /run and read it locally. Only the two seconds
// ending at a confirmed wake may be sent, never the following conversation.
const wakePipe = "/run/techo5/wake-v45.fifo"

type wakeClip struct {
	path string
	pipe os.FileInfo
	pcm  []int16
}

func armedClip(path string, at time.Time, pcm []int16) *wakeClip {
	if len(pcm) != 32000 {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != os.ModeNamedPipe|0600 {
		return nil
	}
	age := at.Sub(info.ModTime())
	if age < 2*time.Second || age > 2*time.Minute {
		return nil
	}
	return &wakeClip{path, info, pcm}
}

func (c *wakeClip) erase() {
	if c != nil {
		clear(c.pcm)
	}
}

func (c *wakeClip) send() {
	if c != nil {
		safe.Go("wake clip", func() {
			if err := c.write(); err != nil {
				slog.Warn("V6 clip unavailable", "err", err)
			}
		})
	}
}

func (c *wakeClip) write() error {
	defer c.erase()
	f, err := os.OpenFile(c.path, os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, c.pipe) || info.Mode() != os.ModeNamedPipe|0600 ||
		!info.ModTime().Equal(c.pipe.ModTime()) || time.Since(info.ModTime()) > 2*time.Minute {
		return errors.New("wake reader changed or expired")
	}
	if err := os.Remove(c.path); err != nil {
		return err
	}
	if err := f.SetWriteDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
		return err
	}
	return binary.Write(f, binary.LittleEndian, c.pcm)
}
