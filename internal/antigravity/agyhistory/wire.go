package agyhistory

import "encoding/binary"

// The agy format is private. Decode only the observed wire fields we need;
// never scrape arbitrary strings from payloads, thinking, or tool output.
func scanWire(b []byte, visit func(int, uint64, []byte)) error {
	for count := 0; len(b) > 0; count++ {
		key, n := binary.Uvarint(b)
		if n <= 0 || key>>3 == 0 || key>>3 >= 1<<29 || count >= 65536 {
			return ErrUnavailable
		}
		b = b[n:]
		var v uint64
		var field []byte
		switch key & 7 {
		case 0:
			v, n = binary.Uvarint(b)
			if n <= 0 {
				return ErrUnavailable
			}
		case 1:
			n = 8
		case 2:
			length, prefix := binary.Uvarint(b)
			if prefix <= 0 || length > uint64(len(b)-prefix) {
				return ErrUnavailable
			}
			n = prefix + int(length)
			field = b[prefix:n]
		case 5:
			n = 4
		default:
			return ErrUnavailable
		}
		if n > len(b) {
			return ErrUnavailable
		}
		visit(int(key>>3), v, field)
		b = b[n:]
	}
	return nil
}

func bytesField(b []byte, field int) ([]byte, error) {
	var out []byte
	err := scanWire(b, func(f int, _ uint64, value []byte) {
		if f == field && value != nil {
			out = value
		}
	})
	return out, err
}
