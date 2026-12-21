package abi

import (
	"bytes"
	"fmt"
	"github.com/vmihailenco/msgpack/v5"
	"io"
)

// decodeHTTPFetchRequestFields validates the full wire before allocation and only decodes known
// scalar/body fields. Unknown values are skipped iteratively, never via the
// library's recursive Skip; headers are inserted without declared-size allocation.
func decodeHTTPFetchRequestFields(data []byte) (HTTPFetchRequest, error) {
	var request HTTPFetchRequest
	if err := ValidateMessagePackFrame(data); err != nil {
		return request, err
	}
	// The SDK envelope is a map/positional array/nil, never an extension
	// wrapping a container. Keep opaque extensions valid only in ignored fields.
	code := data[0]
	if code != 0xc0 && !(code >= 0x80 && code <= 0x9f) && code != 0xdc && code != 0xdd && code != 0xde && code != 0xdf {
		return request, ErrInvalidMessagePackFrame
	}
	reader := bytes.NewReader(data)
	decoder := msgpack.NewDecoder(reader)
	count, err := decoder.DecodeMapLen()
	isMap := err == nil
	names := []string{"no_redirect", "method", "url", "headers", "body", "timeout"}
	if !isMap {
		reader = bytes.NewReader(data)
		decoder = msgpack.NewDecoder(reader)
		count, err = decoder.DecodeArrayLen()
		if err != nil {
			return request, err
		}
		if count > 0 && count != len(names) {
			return request, fmt.Errorf("invalid HTTPFetchRequest positional field count")
		}
	}
	for i := 0; i < count; i++ {
		name := ""
		if isMap {
			name, err = decoder.DecodeString()
			if err != nil {
				return request, err
			}
		} else {
			name = names[i]
		}
		at := len(data) - reader.Len()
		length, err := MessagePackValueSpan(data[at:])
		if err != nil {
			return request, err
		}
		value := data[at : at+length]
		var target any
		switch name {
		case "no_redirect":
			target = &request.NoRedirect
		case "method":
			target = &request.Method
		case "url":
			target = &request.URL
		case "headers":
			err = httpFetchDecodeHeaders(value, &request.Headers)
		case "body":
			target = &request.Body
		case "timeout":
			target = &request.Timeout
		}
		if err != nil {
			return request, err
		}
		if target != nil {
			if err = msgpack.Unmarshal(value, target); err != nil {
				return request, err
			}
		}
		if _, err = reader.Seek(int64(length), io.SeekCurrent); err != nil {
			return request, err
		}
	}
	if reader.Len() != 0 {
		return request, ErrInvalidMessagePackFrame
	}
	return request, nil
}

// The enclosing frame is already structurally valid. Reusing an existing map
// preserves the library's merge behavior for duplicate headers fields.
func httpFetchDecodeHeaders(data []byte, headers *map[string]string) error {
	// DecodeMapLen also accepts undocumented ext-wrapped maps. Reject that
	// shape before it can interpret opaque extension payload as typed strings.
	if len(data) == 0 {
		return ErrInvalidMessagePackFrame
	}
	code := data[0]
	if code != 0xc0 && !(code >= 0x80 && code <= 0x8f) && code != 0xde && code != 0xdf {
		return ErrInvalidMessagePackFrame
	}

	reader := bytes.NewReader(data)
	decoder := msgpack.NewDecoder(reader)
	count, err := decoder.DecodeMapLen()
	if err != nil {
		return err
	}
	if count < 0 {
		*headers = nil
		return nil
	}
	if *headers == nil {
		*headers = make(map[string]string)
	}
	for i := 0; i < count; i++ {
		key, err := decoder.DecodeString()
		if err != nil {
			return err
		}
		value, err := decoder.DecodeString()
		if err != nil {
			return err
		}
		(*headers)[key] = value
	}
	if reader.Len() != 0 {
		return ErrInvalidMessagePackFrame
	}
	return nil
}
