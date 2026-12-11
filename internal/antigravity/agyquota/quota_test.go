package agyquota

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParseHeadlessQuota(t *testing.T) {
	raw := []byte(`{"status":"SUCCESS","response":"raw output", "account":"private@example.invalid","command":{"name":"usage","data":{"groups":[
 {"name":"Gemini Models","buckets":[
 {"window":"weekly","name":"Weekly Limit Remaining","remaining_fraction":0,"reset_time":"2026-12-06T01:02:03Z"},
 {"window":"5h","remaining_fraction":0.5}, {"disabled":true,"remaining_fraction":1},
 {"remaining_fraction":-1}, {"remaining_fraction":null,"reset_time":"2026-12-06T00:00:00Z"}
 ]}, {"name":"Empty","buckets":[]}]}}}`)
	now := time.Now().UTC()
	got, err := parse(raw, now)
	if err != nil || len(got.Groups) != 1 || len(got.Groups[0].Buckets) != 3 || got.FetchedAt != now {
		t.Fatalf("unexpected parse: %+v %v", got, err)
	}
	buckets := got.Groups[0].Buckets
	if buckets[0].Remaining == nil || *buckets[0].Remaining != 0 || buckets[0].ResetAt == nil || *buckets[1].Remaining != 0.5 || buckets[2].Remaining != nil {
		t.Fatal("quota values interpreted incorrectly")
	}
	result, err := json.Marshal(got)
	if err != nil || strings.Contains(string(result), "private@") || strings.Contains(string(result), "raw output") {
		t.Fatal("must never export AGY diagnostic/identity fields")
	}
}

func TestParseRejectsUnstructuredOrEmptyOutput(t *testing.T) {
	for _, raw := range []string{`{"status":"ERROR","error":"sign in"}`, `{"status":"SUCCESS","response":"a model answer"}`, `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}`} {
		if _, err := parse([]byte(raw), time.Now()); err == nil {
			t.Fatal("invalid quota response should not replace the cached value")
		}
	}
}
