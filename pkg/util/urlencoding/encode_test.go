/*
Copyright 2023-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package urlencoding

import (
	"fmt"
	"math"
	"strconv"
	"testing"
)

type Boo struct {
	a *int `url:"a,omitempty"`
	b *int `url:"b,empty=default"`
}

type Hoo struct {
	a *int  `url:"a,omitempty"`
	b *bool `url:"b,omitempty"`
	c *bool `url:"c,omitempty"`
}

type Woo struct {
	a *int `url:"a,omitempty"`
	b *int `url:"b,empty=default"`
	c *int `url:"c,handleundefined"`
	d int  `url:"d,handleundefined"`
}

func TestEncoding(t *testing.T) {
	zero := 0
	b := Boo{a: &zero, b: nil}

	byteB, err := Marshal(b)
	if err != nil {
		t.Fatalf("Error marshalling args: %v", err)
	}

	if string(byteB) != "a=0&b=default" {
		t.Errorf("expected %s, but got %s", "a=0&b=default", string(byteB))
	}
}

func TestEncodingBoolPointer(t *testing.T) {
	zero := 0
	f := false
	b := Hoo{a: &zero, b: nil, c: &f}

	byteB, err := Marshal(b)
	if err != nil {
		t.Fatalf("Error marshalling args: %v", err)
	}

	if string(byteB) != "a=0&c=false" {
		t.Errorf("expected %s, but got %s", "a=0&c=false", string(byteB))
	}
}

type String string

type Foo struct {
	a *String `url:"a,omitempty"`
}

func TestStringPointer(t *testing.T) {
	s := String("fooey")
	foo := Foo{a: &s}
	byteF, err := Marshal(foo)

	if err != nil {
		t.Fatalf("Error marshalling args: %v", err)
	}

	if string(byteF) != "a=fooey" {
		t.Errorf("expected %s, but got %s", "a=fooey", string(byteF))
	}
}

type Moo struct {
	a *uint64 `url:"a,omitempty"`
	b *uint64 `url:"b,omitempty"`
}

// TestEncodingUint64Pointer checks that the largest uint64 is sent in full, as the
// server uses it to mean unlimited, and that a field which is not set is left out.
func TestEncodingUint64Pointer(t *testing.T) {
	unlimited := uint64(math.MaxUint64)
	expected := fmt.Sprintf("a=%d", unlimited)

	byteM, err := Marshal(Moo{a: &unlimited, b: nil})
	if err != nil {
		t.Fatalf("Error marshalling args: %v", err)
	}

	if string(byteM) != expected {
		t.Errorf("expected %s, but got %s", expected, string(byteM))
	}
}

func TestEncodingHandleUndefined(t *testing.T) {
	zero := 0
	minusOne := -1
	fiveHundred := 500
	testcases := []struct {
		field    Woo
		expected string
	}{
		{
			field:    Woo{a: &zero, c: &zero, d: zero},
			expected: "a=0&b=default&c=0&d=undefined",
		},
		{
			field:    Woo{a: &zero, c: &minusOne, d: minusOne},
			expected: "a=0&b=default&c=-1",
		},
		{
			field:    Woo{a: &fiveHundred},
			expected: "a=500&b=default&c=undefined&d=undefined",
		},
		{
			field:    Woo{c: &minusOne, d: zero},
			expected: "b=default&c=-1&d=undefined",
		},
		{
			field:    Woo{a: &zero, b: nil, c: nil, d: zero},
			expected: "a=0&b=default&c=undefined&d=undefined",
		},
		{
			field:    Woo{a: &fiveHundred, b: &fiveHundred, c: &fiveHundred, d: fiveHundred},
			expected: "a=500&b=500&c=500&d=500",
		},
	}

	for _, testcase := range testcases {
		byteF, err := Marshal(testcase.field)

		if err != nil {
			t.Fatalf("Error marshalling args: %v", err)
		}

		if string(byteF) != testcase.expected {
			t.Errorf("expected %s, but got %s", testcase.expected, string(byteF))
		}
	}
}

// ImplementsStringer is a local test struct that implements fmt.Stringer, which is used to ensure encoding works using this custom string implementation.
type ImplementsStringer struct {
	FixedVal *int
	Setting  *string
}

// String implements fmt.Stringer.
func (t *ImplementsStringer) String() string {
	if t == nil {
		return ""
	}

	if t.FixedVal != nil {
		return strconv.Itoa(*t.FixedVal)
	}

	if t.Setting != nil {
		return *t.Setting
	}

	return ""
}

type ImplementsStringerType struct {
	FieldOmitsEmpty *ImplementsStringer `url:"omit_empty_field,omitempty"`
	FieldHasEmpty   *ImplementsStringer `url:"has_empty_field,empty=balanced"`
}

func TestImplementsStringerEncoding(t *testing.T) {
	intVal := 4
	stringVal := "balanced"

	testcases := []struct {
		field    ImplementsStringerType
		expected string
	}{
		{
			field:    ImplementsStringerType{FieldOmitsEmpty: &ImplementsStringer{FixedVal: &intVal}},
			expected: "has_empty_field=balanced&omit_empty_field=4",
		},
		{
			field:    ImplementsStringerType{FieldOmitsEmpty: &ImplementsStringer{Setting: &stringVal}},
			expected: "has_empty_field=balanced&omit_empty_field=balanced",
		},
		{
			field:    ImplementsStringerType{FieldOmitsEmpty: nil, FieldHasEmpty: &ImplementsStringer{FixedVal: &intVal}},
			expected: "has_empty_field=4",
		},
		{
			field:    ImplementsStringerType{FieldOmitsEmpty: nil, FieldHasEmpty: nil},
			expected: "has_empty_field=balanced",
		},
	}

	for _, testcase := range testcases {
		byteResult, err := Marshal(testcase.field)
		if err != nil {
			t.Fatalf("Error marshalling ImplementsStringerType: %v", err)
		}

		if string(byteResult) != testcase.expected {
			t.Errorf("expected %s, but got %s", testcase.expected, string(byteResult))
		}
	}
}
