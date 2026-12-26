// Package jsonlist reads the lists in an answer of a server that nobody trusts.
//
// A decoded list can take about 50 times the bytes that it has as JSON: a server
// can send "{}" hundreds of thousands of times in 1 MiB. So a list is read item
// by item, and the caller counts them, or keeps only what it needs.
package jsonlist

import (
	"bytes"
	"encoding/json"
	"errors"
)

var errNoList = errors.New("the value is not a list")

// Each decodes the items of list one after the other and gives each to f, until
// f returns false. A list that is missing or null has no item. After an error, f
// can have got the items before the bad one.
func Each[T any](list json.RawMessage, f func(item T) (more bool)) error {
	if len(list) == 0 || string(list) == "null" {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(list))
	start, err := d.Token()
	if err != nil {
		return err
	}
	if start != json.Delim('[') {
		return errNoList
	}
	var item, zero T
	for d.More() {
		item = zero
		if err := d.Decode(&item); err != nil {
			return err
		}
		if !f(item) {
			return nil
		}
	}
	return nil
}

// AtMost reports whether list has n items or fewer. It stops at the first one
// that is too many, and it is true for what is not a list.
func AtMost(list json.RawMessage, n int) bool {
	count := 0
	_ = Each(list, func(json.RawMessage) bool {
		count++
		return count <= n
	})
	return count <= n
}
