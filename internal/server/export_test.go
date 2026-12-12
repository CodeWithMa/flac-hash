package server

func Routes() []string {
	out := make([]string, len(routes))
	for i, rt := range routes {
		out[i] = rt.method + " " + rt.path
	}
	return out
}

const (
	MaxLookupBody     = maxLookupBody
	MaxSubmissionBody = maxSubmissionBody
)
