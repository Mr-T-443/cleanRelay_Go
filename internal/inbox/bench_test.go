package inbox

import "testing"

func BenchmarkInboxIdleFastPath(b *testing.B) {
	q := New(nil, nil)
	b.ReportAllocs()
	for b.Loop() {
		if del := q.DeliverNext("sess-1", "read"); len(del) != 0 {
			b.Fatal("unexpected delivery")
		}
	}
}
