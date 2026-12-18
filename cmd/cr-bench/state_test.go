package main

import "testing"

// Keep the dataset constant across revisions. Timed stress runs otherwise
// leave more history on faster servers before the dashboard phase starts.
func BenchmarkFixedState(b *testing.B) {
	suite, err := bootIsolatedSuite(true)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(suite.cleanup)
	for range 400 {
		if err := suite.callMCPRead(suite.client); err != nil {
			b.Fatal(err)
		}
	}
	if err := suite.callWebUIState(suite.client); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if err := suite.callWebUIState(suite.client); err != nil {
				b.Error(err)
				return
			}
		}
	})
}
