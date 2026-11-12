/*
Copyright 2026-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package couchbaseutil

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/couchbase/couchbase-operator/pkg/metrics"

	"github.com/go-logr/logr/funcr"
)

func TestRequestBodyLogging(t *testing.T) {
	metrics.InitMetrics()

	const body = "password=sheilakijawani"

	received := make(chan string, 1)

	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		received <- string(data)
	}))
	defer server.Close()

	var logs strings.Builder

	logger := funcr.New(func(_, args string) { logs.WriteString(args) }, funcr.Options{Verbosity: 2})
	client := New(context.Background(), "test", "Administrator", "password", logger)

	methods := map[string]RequestMethod{
		"Patch":             (*Client).Patch,
		"Post":              (*Client).Post,
		"PostJSON":          (*Client).PostJSON,
		"PostNoContentType": (*Client).PostNoContentType,
		"Put":               (*Client).Put,
		"PutJSON":           (*Client).PutJSON,
	}

	for name, method := range methods {
		for _, sensitive := range []bool{false, true} {
			logs.Reset()

			request := NewRequest(method, "/", []byte(body), nil)
			if sensitive {
				request.Sensitive()
			}

			if err := request.On(client, server.URL); err != nil {
				t.Fatalf("%s: %v", name, err)
			}

			if sent := <-received; sent != body {
				t.Errorf("%s: sent body %q, expected %q", name, sent, body)
			}

			if logged := strings.Contains(logs.String(), body); logged == sensitive {
				t.Errorf("%s: sensitive=%v, body logged=%v: %s", name, sensitive, logged, logs.String())
			}

			if redacted := strings.Contains(logs.String(), redactedBody); redacted != sensitive {
				t.Errorf("%s: sensitive=%v, placeholder logged=%v: %s", name, sensitive, redacted, logs.String())
			}
		}
	}
}
