package mail

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHub(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /threads", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Synced-At", "70")
		if r.Header.Get("If-None-Match") == `"1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"1"`)
		io.WriteString(w, `{"threads":[{"id":"a","sender":"Lin","mood":"upset","received_at":60,"state":"drafted"}]}`)
	})
	mux.HandleFunc("PUT /threads/a/replies/1", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"id":"a","chosen":1,"replies":[{},{"direction":"Refund","draft":"theirs","version":4}]}`)
	})
	mux.HandleFunc("GET /threads/expired", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/sign-in", http.StatusFound) })
	mux.HandleFunc("GET /sign-in", func(w http.ResponseWriter, r *http.Request) { t.Error("followed the way to the sign-in page") })
	server := httptest.NewServer(mux)
	defer server.Close()
	hub := &Hub{Base: server.URL + "/", HTTP: server.Client()}

	list, err := hub.List(t.Context())
	if err != nil || !list.Changed || len(list.Threads) != 1 || list.Threads[0].From != "Lin" || list.Threads[0].Mood != Upset || list.Threads[0].State != Drafted {
		t.Fatalf("the first list is %+v, %v", list, err)
	}
	if list, err := hub.List(t.Context()); list.Changed || list.Synced.Unix() != 70 || err != nil {
		t.Fatalf("an unchanged list is %+v, %v", list, err)
	}
	if _, err := hub.Thread(t.Context(), "hidden"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a hidden thread answers %v", err)
	}
	if _, err := hub.Thread(t.Context(), "expired"); err == nil {
		t.Fatal("takes a sign-in page for a thread")
	}
	_, err = hub.Save(t.Context(), "a", 1, "mine", 3)
	conflict, ok := errors.AsType[*Conflict](err)
	if !ok || conflict.Thread.Replies[1].Version != 4 {
		t.Fatalf("a stale save answers %v", err)
	}
}
