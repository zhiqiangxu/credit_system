package service

// Result is the common envelope returned by all service-layer entrypoints.
// Body is already JSON-marshaled; the handler writes Status + Body verbatim
// and adds the replay header when Replayed=true.
type Result struct {
	Status   int
	Body     []byte
	Replayed bool
}
