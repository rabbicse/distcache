// Test access to pipeline batching.
package server

// SetBatchHook makes f see the size of every pipeline batch that runs. Call
// it with nil to remove it, and only while no client is connected.
func SetBatchHook(f func(n int)) { batchHook = f }
