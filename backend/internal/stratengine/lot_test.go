package stratengine

// lotOf is an executor LotSizeOf that knows one lot size for every contract.
func lotOf(n int64) func(string) (int64, error) {
	return func(string) (int64, error) { return n, nil }
}
