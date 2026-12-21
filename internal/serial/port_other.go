//go:build !linux

package serial

import (
	"context"
	"fmt"
)

type serialPort struct{}

func openPort(device string, baudRate int, setDTR, setRTS bool) (*serialPort, string, error) {
	return nil, "", fmt.Errorf("native Linux termios serial port %q is only supported on Linux", device)
}

func (p *serialPort) ReadContext(ctx context.Context, buf []byte) (int, error) {
	return 0, fmt.Errorf("unsupported platform")
}

func (p *serialPort) Write(data []byte) (int, error) {
	return 0, fmt.Errorf("unsupported platform")
}

func (p *serialPort) Close() error {
	return nil
}

