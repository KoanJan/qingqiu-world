// Package startupprotocol writes the backend's startup records for Electron.
package startupprotocol

import (
	"encoding/json"
	"fmt"
	"io"
)

// Record is a startup notification built by a protocol constructor.
type Record struct {
	payload payload
}

type payload struct {
	Code       string            `json:"code"`
	Diagnostic string            `json:"diagnostic,omitempty"`
	Params     map[string]string `json:"params,omitempty"`
}

// Ready reports that the backend has started listening.
func Ready() Record {
	return Record{payload: payload{Code: nameReady}}
}

// Failure builds a record for a failure that has no display parameters.
func Failure(code ErrorCode, diagnostic string) Record {
	return failure(code.wireName(), diagnostic, nil)
}

func failure(code, diagnostic string, params map[string]string) Record {
	return Record{payload: payload{Code: code, Diagnostic: diagnostic, Params: params}}
}

// Write emits one prefixed JSON line to the backend's startup stream.
func Write(w io.Writer, record Record) error {
	data, err := json.Marshal(record.payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s%s\n", messagePrefix, data)
	return err
}
