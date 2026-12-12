package version

var Current = "unknown"

func String() string {
	if Current == "unknown" {
		return Current
	}
	return "v" + Current
}
