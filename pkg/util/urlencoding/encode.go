/*
Copyright 2020-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package urlencoding

import (
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"strings"

	"github.com/couchbase/couchbase-operator/pkg/errors"
)

var ErrTypeUnsupported = fmt.Errorf("unsupported urlencoding type")

// isEmptyValue checks for an unset value in the context of 'omitempty' being set.
func isEmptyValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.String:
		return v.String() == ""
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0.0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Slice:
		return v.Len() == 0
	case reflect.Ptr:
		return v.IsNil()
	}

	return false
}

// isNegativeOne checks if the value is -1.
func isNegativeOne(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.String:
		return false
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == -1
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return false
	case reflect.Float32, reflect.Float64:
		return v.Float() == -1
	case reflect.Bool:
		return false
	case reflect.Slice:
		return false
	case reflect.Ptr:
		return false
	}

	return false
}

// encode takes a value and casts it to a string.
func encode(v reflect.Value) (string, error) {
	switch v.Kind() {
	case reflect.String:
		return v.String(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(v.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(v.Uint(), 10), nil
	case reflect.Float32, reflect.Float64:
		return strconv.FormatFloat(v.Float(), 'f', -1, 64), nil
	case reflect.Bool:
		return strconv.FormatBool(v.Bool()), nil
	case reflect.Slice:
		items := make([]string, v.Len())

		for i := 0; i < v.Len(); i++ {
			item, err := encode(v.Index(i))
			if err != nil {
				return "", err
			}

			items[i] = item
		}

		return "[" + strings.Join(items, ",") + "]", nil
	case reflect.Ptr:
		nv := v.Elem()

		switch nv.Kind() {
		case reflect.Bool:
			return strconv.FormatBool(nv.Bool()), nil
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return strconv.FormatInt(nv.Int(), 10), nil
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return strconv.FormatUint(nv.Uint(), 10), nil
		case reflect.String:
			return nv.String(), nil
		}
	}

	// As a fallback, check if the value implements fmt.Stringer interface.
	if v.CanInterface() {
		if stringer, ok := v.Interface().(fmt.Stringer); ok {
			return stringer.String(), nil
		}
	}

	return "", fmt.Errorf("unsupported type %v %v: %w", v, v.Type(), errors.NewStackTracedError(ErrTypeUnsupported))
}

// options is an array of options.
type tagOptions []string

// parseTag splits up an options string into a field name and list of options.
func parseTag(t string) (string, tagOptions) {
	fields := strings.Split(t, ",")
	if len(fields) == 0 {
		return "", nil
	}

	return fields[0], fields[1:]
}

// contains returns whether an option is specified in an option list.
func (o tagOptions) contains(option string) bool {
	for _, opt := range o {
		if opt == option {
			return true
		}
	}

	return false
}

// Marshal takes an anonymous stru t and returns a URL encoded key/value mapping.
// Much like json encoding the struct is tagged to indicate that the field should
// be marshaled into a mapping.
//
// The tag used by this module is 'url'.  The first tag value is the encoded key name.
//
// The 'omitempty' option causes the encoder to ignore type specific zero values e.g.
// empty strings or integers set to zero
//
// Fields if anonymously tagged (typically structs) are recursively marshalled in
// depth first order, with key-value pairs flattened.
func Marshal(m interface{}) ([]byte, error) {
	// Buffer for building a key/value mapping
	data := &url.Values{}
	if err := marshal(m, data); err != nil {
		return nil, errors.NewStackTracedError(err)
	}

	return []byte(data.Encode()), nil
}

// marshal is the internal recursive encoding function.
func marshal(m interface{}, data *url.Values) error {
	// If this is a pointer to a struct dereference it.  The value gives us
	// access to the individual field values
	v := reflect.ValueOf(m)
	if v.Kind() == reflect.Ptr {
		v = v.Elem()
	}

	// From the type we can access the tags of individual fields within
	// a struct
	t := v.Type()

	for i := 0; i < t.NumField(); i++ {
		st := t.Field(i)
		fv := v.FieldByName(st.Name)

		// Discard fields who aren't tagged as URL encoded
		tag, ok := st.Tag.Lookup("url")
		if !ok {
			continue
		}

		// Parse the tag extracting encoded field name and any options
		name, options := parseTag(tag)
		if name == "" {
			// If it's a pointer type, dereference it, ignore nil values
			if fv.Kind() == reflect.Ptr {
				if fv.Interface() == reflect.Zero(fv.Type()).Interface() {
					continue
				}

				fv = fv.Elem()
			}

			// Handle depth first recursion for nested structs
			switch fv.Kind() {
			case reflect.Struct:
				if err := marshal(fv.Interface(), data); err != nil {
					return err
				}
			default:
				return fmt.Errorf("unhandled type %v for field %s: %w", fv.Kind(), st.Name, errors.NewStackTracedError(ErrTypeUnsupported))
			}

			continue
		}

		dataValue := checkEmptyValues(options, fv)
		if strings.Contains(dataValue, "nil") {
			continue
		} else if !strings.Contains(dataValue, "empty") {
			data.Set(name, dataValue)
			continue
		}
		// Finally encode the struct value
		encoded, err := encode(fv)
		if err != nil {
			return err
		}

		data.Set(name, encoded)
	}

	return nil
}

func checkEmptyValues(options tagOptions, fv reflect.Value) string {
	// Ignore empty values
	if options.contains("omitempty") && isEmptyValue(fv) {
		return "nil"
	}

	if options.contains("emptyisnull") && isEmptyValue(fv) {
		return ""
	}

	// Handle server versions that accept "undefined" or omit the value if not. This requires the value to be set to "-1" when a server version can't handle "undefined" (<7.1.0)
	if options.contains("handleundefined") {
		if isEmptyValue(fv) {
			return "undefined"
		}

		if isNegativeOne(fv) {
			return "nil"
		}
	}

	// Pass custom option
	if isEmptyValue(fv) {
		var optionPosition int

		optionFound := false

		for p, v := range options {
			if strings.Contains(v, "empty=") {
				optionPosition = p
				optionFound = true

				break
			}
		}

		if len(options) != 0 && optionFound {
			dataValue := strings.Split(options[optionPosition], "=")
			return dataValue[1]
		}
	}

	return "empty"
}
