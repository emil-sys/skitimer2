//go:build linux

package serial

import (
	"context"
	"errors"
	"fmt"
	"io"

	"golang.org/x/sys/unix"
)

type serialPort struct {
	fd int
}

// openPort opens the Linux serial TTY device in pure Go (CGO_ENABLED=0), configures
// 8N1 raw mode at baudRate, and sets DTR/RTS via TIOCMGET/TIOCMSET ioctl.
// A non-nil controlWarning indicates that DTR/RTS ioctl failed, while the port remains usable.
func openPort(device string, baudRate int, setDTR, setRTS bool) (port *serialPort, controlWarning string, err error) {
	fd, err := unix.Open(device, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", fmt.Errorf("open %s: %w", device, err)
	}

	cleanup := true
	defer func() {
		if cleanup {
			_ = unix.Close(fd)
		}
	}()

	baudConst, err := baudToConstant(baudRate)
	if err != nil {
		return nil, "", err
	}

	termios, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return nil, "", fmt.Errorf("tcgets %s: %w", device, err)
	}

	// Raw 8N1 mode: disable input/output/line processing and flow control.
	termios.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP |
		unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON | unix.IXOFF | unix.IXANY
	termios.Oflag &^= unix.OPOST
	termios.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	termios.Cflag &^= unix.CSIZE | unix.PARENB | unix.CSTOPB | unix.CRTSCTS | unix.CBAUD
	termios.Cflag |= unix.CS8 | unix.CREAD | unix.CLOCAL | baudConst
	termios.Ispeed = baudConst
	termios.Ospeed = baudConst

	// Non-blocking poll drives waits, so VMIN=0, VTIME=0 avoids blocking in read().
	termios.Cc[unix.VMIN] = 0
	termios.Cc[unix.VTIME] = 0

	if err := unix.IoctlSetTermios(fd, unix.TCSETS, termios); err != nil {
		return nil, "", fmt.Errorf("tcsets %s: %w", device, err)
	}

	// Set DTR / RTS modem control lines; if ioctl fails, log a warning and continue reading.
	if setDTR || setRTS {
		if warnErr := setModemControl(fd, setDTR, setRTS); warnErr != nil {
			controlWarning = warnErr.Error()
		}
	}

	cleanup = false
	return &serialPort{fd: fd}, controlWarning, nil
}

func setModemControl(fd int, setDTR, setRTS bool) error {
	bits, err := unix.IoctlGetInt(fd, unix.TIOCMGET)
	if err != nil {
		return fmt.Errorf("TIOCMGET failed: %w", err)
	}
	if setDTR {
		bits |= unix.TIOCM_DTR
	} else {
		bits &^= unix.TIOCM_DTR
	}
	if setRTS {
		bits |= unix.TIOCM_RTS
	} else {
		bits &^= unix.TIOCM_RTS
	}
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCMSET, bits); err != nil {
		return fmt.Errorf("TIOCMSET failed: %w", err)
	}
	return nil
}

// ReadContext waits up to 500ms slices via poll(2) so context cancellation and USB
// unplug events (POLLHUP/POLLERR) are detected promptly without busy waiting.
func (p *serialPort) ReadContext(ctx context.Context, buf []byte) (int, error) {
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}

		fds := []unix.PollFd{
			{
				Fd:     int32(p.fd),
				Events: unix.POLLIN,
			},
		}
		nReady, err := unix.Poll(fds, 500)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return 0, fmt.Errorf("poll serial fd: %w", err)
		}
		if nReady == 0 {
			continue
		}

		revents := fds[0].Revents
		if revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			return 0, io.EOF
		}

		if revents&unix.POLLIN != 0 {
			n, err := unix.Read(p.fd, buf)
			if err != nil {
				if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
					continue
				}
				return 0, fmt.Errorf("read serial fd: %w", err)
			}
			if n == 0 {
				return 0, io.EOF
			}
			return n, nil
		}
	}
}

func (p *serialPort) Write(data []byte) (int, error) {
	return unix.Write(p.fd, data)
}

func (p *serialPort) Close() error {
	if p.fd < 0 {
		return nil
	}
	err := unix.Close(p.fd)
	p.fd = -1
	return err
}

func baudToConstant(baud int) (uint32, error) {
	switch baud {
	case 1200:
		return unix.B1200, nil
	case 2400:
		return unix.B2400, nil
	case 4800:
		return unix.B4800, nil
	case 9600:
		return unix.B9600, nil
	case 19200:
		return unix.B19200, nil
	case 38400:
		return unix.B38400, nil
	case 57600:
		return unix.B57600, nil
	case 115200:
		return unix.B115200, nil
	default:
		return 0, fmt.Errorf("unsupported baud rate %d", baud)
	}
}

