package remote

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"

	"google.golang.org/protobuf/proto"
)

const maxFrame = 1 << 20

func ReadMessage(r *bufio.Reader, msg proto.Message) error {
	size, err := binary.ReadUvarint(r)
	if err != nil {
		return err
	}
	if size == 0 || size > maxFrame {
		return fmt.Errorf("%w: frame size %d", ErrProtocol, size)
	}
	data := make([]byte, int(size))
	if _, err := io.ReadFull(r, data); err != nil {
		return err
	}
	if err := proto.Unmarshal(data, msg); err != nil {
		return fmt.Errorf("%w: invalid protobuf", ErrProtocol)
	}
	return nil
}

func WriteMessage(w io.Writer, msg proto.Message) error {
	size := proto.Size(msg)
	if size == 0 || size > maxFrame {
		return fmt.Errorf("%w: frame size %d", ErrProtocol, size)
	}
	frame, err := proto.MarshalOptions{}.MarshalAppend(binary.AppendUvarint(nil, uint64(size)), msg)
	if err != nil {
		return fmt.Errorf("%w: encode protobuf", ErrProtocol)
	}
	n, err := w.Write(frame)
	if err == nil && n != len(frame) {
		return io.ErrShortWrite
	}
	return err
}
