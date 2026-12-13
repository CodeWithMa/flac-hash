package signup

import (
	"bytes"
	"html/template"
	"net/http"
)

type outcome int

const (
	denied outcome = iota
	badState
	upstreamFailed
	disabled
	internalFailed
	rateLimited
	crossSite
)

type errorPage struct {
	Status  int
	Title   string
	Message string
	Retry   bool
}

var outcomes = [...]errorPage{
	denied:         {http.StatusForbidden, "Sign-up cancelled", "You did not let this server read your MusicBrainz profile, so it made no key.", true},
	badState:       {http.StatusBadRequest, "Sign-up expired", "This sign-in did not start here or is more than 10 minutes old.", true},
	upstreamFailed: {http.StatusBadGateway, "MusicBrainz sign-in failed", "MusicBrainz did not confirm who you are. Try again later.", true},
	disabled:       {http.StatusForbidden, "Account disabled", "The operator of this server disabled the submitter of this MusicBrainz account, so it gets no key.", false},
	internalFailed: {http.StatusInternalServerError, "Sign-up failed", "This server could not make a key. Try again later.", true},
	rateLimited:    {http.StatusTooManyRequests, "Too many sign-ups", "Too many sign-ups came from your network. Try again later.", false},
	crossSite:      {http.StatusForbidden, "Sign-up refused", "This sign-up did not start from this server's page.", true},
}

func fail(w http.ResponseWriter, o outcome) {
	p := outcomes[o]
	render(w, p.Status, "error", p)
}

type keyPage struct {
	Key    string
	Server string
}

var pages = template.Must(template.New("").Parse(`
{{define "top"}}<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.}} - flac-hash</title>
</head>
<body>
<h1>{{.}}</h1>
{{end}}

{{define "bottom"}}</body>
</html>
{{end}}

{{define "start"}}{{template "top" "Get a flac-hash API key"}}
<p>Sign in with your MusicBrainz account to get an API key for submitting to this flac-hash server.</p>
<p>The server stores one keyed hash of your MusicBrainz user ID, so that it knows you when you sign in again. It stores nothing else about your account: not your name, your email address, or a MusicBrainz token.</p>
<p>If you already have a key, signing in again replaces it. Your old key stops working at once. What you submitted with it stays.</p>
<form method="post" action="` + Path + `"><button type="submit">Sign in with MusicBrainz</button></form>
{{template "bottom"}}{{end}}

{{define "key"}}{{template "top" "Your flac-hash API key"}}
<p>This page shows the key once. Copy it now.</p>
<pre>export FLAC_HASH_SERVER={{.Server}}
export FLAC_HASH_API_KEY={{.Key}}
flac-hash submit ~/Music/Album</pre>
<p>To keep the key out of your shell history and environment, save it in a file that only you can read, and name the file with <code>-api-key-file</code>:</p>
<pre>(umask 077; echo {{.Key}} &gt; ~/.flac-hash-key)
flac-hash submit -server {{.Server}} -api-key-file ~/.flac-hash-key ~/Music/Album</pre>
<p>Signing in again gives you a new key and stops this one.</p>
{{template "bottom"}}{{end}}

{{define "error"}}{{template "top" .Title}}
<p>{{.Message}}</p>
{{if .Retry}}<p><a href="` + Path + `">Start again</a></p>{{end}}
{{template "bottom"}}{{end}}
`))

func render(w http.ResponseWriter, status int, page string, data any) {
	var b bytes.Buffer
	if err := pages.ExecuteTemplate(&b, page, data); err != nil {
		panic(err)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}
