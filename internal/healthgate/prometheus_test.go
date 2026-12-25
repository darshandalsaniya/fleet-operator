package healthgate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPrometheusCheck(t *testing.T) {
	tests := []struct {
		name        string
		statusCode  int
		body        string
		version     string
		maxErrorPct int32
		wantPassed  bool
		wantHasData bool
		wantPct     float64
		wantMsg     string
		wantErr     string
	}{
		{
			name:        "healthy zero errors",
			statusCode:  http.StatusOK,
			body:        `{"status":"success","data":{"resultType":"vector","result":[{"value":[1700000000,"0"]}]}}`,
			version:     "v2",
			maxErrorPct: 5,
			wantPassed:  true,
			wantHasData: true,
			wantPct:     0,
			wantMsg:     "within limit 5%",
		},
		{
			name:        "exactly at threshold passes",
			statusCode:  http.StatusOK,
			body:        `{"status":"success","data":{"resultType":"vector","result":[{"value":[1700000000,"5"]}]}}`,
			version:     "v2",
			maxErrorPct: 5,
			wantPassed:  true,
			wantHasData: true,
			wantPct:     5,
			wantMsg:     "within limit 5%",
		},
		{
			name:        "above threshold fails",
			statusCode:  http.StatusOK,
			body:        `{"status":"success","data":{"resultType":"vector","result":[{"value":[1700000000,"27.34"]}]}}`,
			version:     "v3",
			maxErrorPct: 5,
			wantPassed:  false,
			wantHasData: true,
			wantPct:     27.34,
			wantMsg:     "exceeds limit 5%",
		},
		{
			name:        "empty result means no data",
			statusCode:  http.StatusOK,
			body:        `{"status":"success","data":{"resultType":"vector","result":[]}}`,
			version:     "v2",
			maxErrorPct: 5,
			wantPassed:  false,
			wantHasData: false,
			wantMsg:     "no traffic data",
		},
		{
			name:        "NaN sample means no data",
			statusCode:  http.StatusOK,
			body:        `{"status":"success","data":{"resultType":"vector","result":[{"value":[1700000000,"NaN"]}]}}`,
			version:     "v2",
			maxErrorPct: 5,
			wantPassed:  false,
			wantHasData: false,
			wantMsg:     "no valid traffic data",
		},
		{
			name:        "HTTP error returns error",
			statusCode:  http.StatusInternalServerError,
			body:        `boom`,
			version:     "v2",
			maxErrorPct: 5,
			wantErr:     "HTTP 500",
		},
		{
			name:        "prometheus status error returns error",
			statusCode:  http.StatusOK,
			body:        `{"status":"error","error":"bad_data"}`,
			version:     "v2",
			maxErrorPct: 5,
			wantErr:     "bad_data",
		},
		{
			name:        "invalid json returns error",
			statusCode:  http.StatusOK,
			body:        `{not json`,
			version:     "v2",
			maxErrorPct: 5,
			wantErr:     "decode prometheus response",
		},
		{
			name:        "non-string sample returns error",
			statusCode:  http.StatusOK,
			body:        `{"status":"success","data":{"resultType":"vector","result":[{"value":[1700000000,12]}]}}`,
			version:     "v2",
			maxErrorPct: 5,
			wantErr:     "unexpected prometheus sample value",
		},
		{
			name:        "unparseable float returns error",
			statusCode:  http.StatusOK,
			body:        `{"status":"success","data":{"resultType":"vector","result":[{"value":[1700000000,"abc"]}]}}`,
			version:     "v2",
			maxErrorPct: 5,
			wantErr:     "parse prometheus sample",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotPath, gotQuery string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotQuery = r.URL.Query().Get("query")
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()

			p := &Prometheus{URL: srv.URL + "/", Client: srv.Client()}
			res, err := p.Check(context.Background(), tt.version, tt.maxErrorPct)
			if gotPath != "/api/v1/query" {
				t.Errorf("path = %q, want /api/v1/query", gotPath)
			}
			if !strings.Contains(gotQuery, `version="`+tt.version+`"`) {
				t.Errorf("query %q does not scope version %q", gotQuery, tt.version)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("got err = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if res.Passed != tt.wantPassed || res.HasData != tt.wantHasData || res.ErrorPercent != tt.wantPct {
				t.Errorf("got %+v, want Passed=%v HasData=%v ErrorPercent=%v", res, tt.wantPassed, tt.wantHasData, tt.wantPct)
			}
			if !strings.Contains(res.Message, tt.wantMsg) {
				t.Errorf("message %q does not contain %q", res.Message, tt.wantMsg)
			}
		})
	}
}

func TestPrometheusEmptyURL(t *testing.T) {
	p := &Prometheus{}
	_, err := p.Check(context.Background(), "v2", 5)
	if err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("got err = %v, want empty URL error", err)
	}
}
