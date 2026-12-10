package featurevisor

import (
	"sync"
	"testing"
)

// Modules come and go, subscribing to diagnostics, while getters report them
// from other goroutines, for the race detector.
func TestModuleDiagnosticSubscriptionsChangeWhileGettersRun(t *testing.T) {
	level := LogLevelFatal
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: `{"schemaVersion":"4","revision":"1","segments":{},"features":{"paid":{"bucketBy":"userId","traffic":[{"key":"everyone","conditions":"*","percentage":100000}]}},"variables":{}}`,
		LogLevel: &level,
	})
	defer f.Close()
	stop := make(chan struct{})
	var changes sync.WaitGroup
	changes.Add(1)
	go func() {
		defer changes.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			remove := f.AddModule(&FeaturevisorModule{Name: "listening", Setup: func(api FeaturevisorModuleApi) {
				api.OnDiagnostic(func(FeaturevisorDiagnostic) {}, FeaturevisorModuleDiagnosticOptions{LogLevel: LogLevelDebug})
			}})
			remove()
		}
	}()
	var readers sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for read := 0; read < 300; read++ {
				f.IsEnabled("paid", Context{"userId": "user-1"})
				f.IsEnabled("missing")
			}
		}()
	}
	readers.Wait()
	close(stop)
	changes.Wait()
}
