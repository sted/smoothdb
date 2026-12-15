package database

import "net/http"

// The read marker (Prefer: read-marker) is where the next incremental read
// of a client starts. A function of the database, the provider, answers it:
// Database.ReadMarkerFunction names it. SmoothDB calls the provider, with no
// argument, in a statement of its own before the rows, in the same batch, and
// answers its value in the Read-Marker header. With READ COMMITTED each
// statement has its snapshot, so the marker is never later than the rows: a
// write that commits between the two is read now and again on the next visit,
// never missed. The value is opaque here; misc/read_marker.sql is a provider
// on the transaction ids of PostgreSQL.

// readMarkerQuery is the statement of the provider, "" when no function is
// configured. The name comes from the configuration, never from a request.
func readMarkerQuery() string {
	if dbe == nil || dbe.config.ReadMarkerFunction == "" {
		return ""
	}
	return "SELECT " + quoteParts(dbe.config.ReadMarkerFunction) + "()::text"
}

// maxReadMarker is the longest marker that SmoothDB answers.
const maxReadMarker = 160

// validReadMarker says whether a provider's value can travel in a header as
// it is: 1 to 160 ASCII letters, digits or characters of "._~-".
func validReadMarker(marker string) bool {
	if marker == "" || len(marker) > maxReadMarker {
		return false
	}
	for i := 0; i < len(marker); i++ {
		c := marker[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.' || c == '_' || c == '~' || c == '-':
		default:
			return false
		}
	}
	return true
}

// invalidReadMarker is the error of a provider that answers no usable value:
// the read fails, so that no client takes a marker from it.
func invalidReadMarker() *RequestError {
	return &RequestError{
		Status:  http.StatusInternalServerError,
		Message: "The read marker provider returned an invalid value",
		Hint:    "The function of Database.ReadMarkerFunction must return one value of 1 to 160 ASCII letters, digits or characters of '._~-'",
	}
}
