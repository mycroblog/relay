// SPDX-License-Identifier: AGPL-3.0-only

package recordlog_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

func TestCodec(t *testing.T) {
	kinds := []kernel.Kind{kernel.Create, kernel.ServerBoost, kernel.ActorUpdate, kernel.ActorDelete, kernel.Undo}
	for i, k := range kinds {
		r := kernel.Record{ID: "0190a000-0000-7000-8000-000000000001", Partition: i * 63, Kind: k, Activity: "https://a.example/1",
			Actor: "https://a.example/あ", Object: "o", Sender: "a.example", Visibility: kernel.Unlisted, Relayed: i%2 == 0,
			Signatures: kernel.Signatures{LD: kernel.Unverifiable, Proof: kernel.Absent}, Body: []byte{0, 1, 0xff, '{'}}
		if i%2 == 1 {
			r.Received = time.Date(2026, 12, 15, 1, 2, 3, 456789, time.UTC)
		}
		b, err := recordlog.Encode(r)
		if err != nil || int64(len(b)) != r.Size()+recordlog.Overhead {
			t.Fatalf("%d bytes of %d: %v", len(b), r.Size(), err)
		}
		got, err := recordlog.Decode(b)
		if err != nil || !reflect.DeepEqual(got, r) {
			t.Fatalf("%+v\n%+v %v", got, r, err)
		}
		for n := range recordlog.Overhead + 10 {
			if _, err := recordlog.Decode(b[:n]); err == nil {
				t.Fatalf("decoded %d bytes", n)
			}
		}
	}
	if _, err := recordlog.Encode(kernel.Record{Kind: "a-kind-that-is-too-long"}); err == nil {
		t.Fatal("a long kind")
	}
}
