package topolab

// Download links on the API's own origin carry the API key; links to any other
// host, and redirects to one, never do. A refused link is an *Error with the
// link's code.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const (
	lkOwnP    = "/v1/dataset/" + lkTable + "/exports/file"
	lkOwn     = "GET " + lkOwnP
	lkOwnQ    = "format=csv&bundle=file&month=2026-12&lid=tok123"
	lkDocP    = "/v1/dataset/" + lkTable + "/exports/documents/columns.json"
	lkDocName = "GET " + lkDocP
)

// lkOwnReady is a ready answer whose link is on the API itself.
func lkOwnReady(api *lkServer, extra map[string]any) lkReply {
	body := map[string]any{"state": "ready", "url": api.URL + lkOwnP + "?" + lkOwnQ, "month": "2026-12", "build": lkBuild}
	for k, v := range extra {
		body[k] = v
	}
	return lkReply{status: 200, json: body}
}

func TestLinkOnTheAPIOriginCarriesTheKey(t *testing.T) {
	routes := map[string][]lkReply{lkOwn: one(lkReply{status: 200, body: lkLinkCSV})}
	api := newLkServer(t, routes)
	routes[lkLink] = one(lkOwnReady(api, nil))
	ds, _ := lkDataset(t, api)
	out := filepath.Join(t.TempDir(), "x.csv")

	if err := ds.Download(context.Background(), out, "csv"); err != nil {
		t.Fatal(err)
	}

	if got := lkRead(t, out); got != lkLinkCSV {
		t.Errorf("file = %q", got)
	}
	fetched := api.first(lkOwn)
	if fetched.header.Get("X-API-Key") != lkKey {
		t.Errorf("link key = %q", fetched.header.Get("X-API-Key"))
	}
	if fetched.uri != lkOwnP+"?"+lkOwnQ {
		t.Errorf("link URI = %q", fetched.uri)
	}
}

func TestRelativeLinkCarriesTheKey(t *testing.T) {
	routes := map[string][]lkReply{
		lkLink: one(lkReply{status: 200, json: map[string]any{"state": "ready", "url": lkOwnP + "?" + lkOwnQ, "build": lkBuild}}),
		lkOwn:  one(lkReply{status: 200, body: lkLinkCSV}),
	}
	api := newLkServer(t, routes)
	ds, _ := lkDataset(t, api)
	if err := ds.Download(context.Background(), filepath.Join(t.TempDir(), "x.csv"), "csv"); err != nil {
		t.Fatal(err)
	}
	if api.first(lkOwn).header.Get("X-API-Key") != lkKey {
		t.Errorf("relative link lost the key")
	}
}

func TestDocumentsOnTheAPIOriginCarryTheKeyAndForeignOnesDoNot(t *testing.T) {
	storage := newLkServer(t, map[string][]lkReply{"GET /doc/osm.txt": one(lkReply{status: 200, body: "n"})})
	routes := map[string][]lkReply{
		lkOwn:     one(lkReply{status: 200, body: lkLinkCSV}),
		lkDocName: one(lkReply{status: 200, body: "{}"}),
	}
	api := newLkServer(t, routes)
	routes[lkLink] = one(lkOwnReady(api, map[string]any{"documents": map[string]any{
		"columns": api.URL + lkDocP + "?tier=standard&month=2026-12",
		"notices": []any{map[string]any{"name": "osm.txt", "url": storage.URL + "/doc/osm.txt"}},
	}}))
	ds, _ := lkDataset(t, api)

	if err := ds.Download(context.Background(), filepath.Join(t.TempDir(), "x.csv"), "csv"); err != nil {
		t.Fatal(err)
	}

	if api.first(lkDocName).header.Get("X-API-Key") != lkKey {
		t.Errorf("own document lost the key")
	}
	if _, ok := storage.first("GET /doc/osm.txt").header["X-Api-Key"]; ok {
		t.Errorf("foreign document carried the key")
	}
}

func TestRedirectToAnotherHostDropsTheKey(t *testing.T) {
	storage := newLkServer(t, map[string][]lkReply{lkSigned: one(lkReply{status: 200, body: lkLinkCSV})})
	routes := map[string][]lkReply{}
	api := newLkServer(t, routes)
	routes[lkLink] = one(lkOwnReady(api, nil))
	routes[lkOwn] = one(lkReply{status: 302, headers: map[string]string{"Location": storage.URL + lkSignedP + "?" + lkQuery}})
	ds, _ := lkDataset(t, api)
	out := filepath.Join(t.TempDir(), "x.csv")

	if err := ds.Download(context.Background(), out, "csv"); err != nil {
		t.Fatal(err)
	}

	if got := lkRead(t, out); got != lkLinkCSV {
		t.Errorf("file = %q", got)
	}
	if _, ok := storage.first(lkSigned).header["X-Api-Key"]; ok {
		t.Errorf("the redirect target received the API key")
	}
}

func TestRefusedLinksAreTypedErrorsWithTheirCode(t *testing.T) {
	cases := []struct {
		status int
		code   string
		kind   Kind
	}{
		{410, "LINK_EXPIRED", KindValidation},
		{404, "LINK_NOT_FOUND", KindNotFound},
		{403, "LINK_WRONG_CALLER", KindAccessDenied},
		{403, "LINK_NOT_CHARGED", KindAccessDenied},
	}
	for _, c := range cases {
		t.Run(c.code, func(t *testing.T) {
			routes := map[string][]lkReply{}
			api := newLkServer(t, routes)
			routes[lkLink] = one(lkOwnReady(api, nil))
			routes[lkOwn] = one(lkReply{status: c.status, json: map[string]any{"code": c.code, "message": "Ask for a new link."}})
			ds, _ := lkDataset(t, api)
			out := filepath.Join(t.TempDir(), "x.csv")

			err := ds.Download(context.Background(), out, "csv")

			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("err = %v", err)
			}
			if apiErr.StatusCode != c.status || string(apiErr.Code) != c.code || apiErr.Kind != c.kind {
				t.Errorf("got status %d code %q kind %q", apiErr.StatusCode, apiErr.Code, apiErr.Kind)
			}
			if apiErr.Message != "Ask for a new link." {
				t.Errorf("message = %q", apiErr.Message)
			}
			if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
				t.Errorf("a file was left at %s", out)
			}
		})
	}
}

func TestRedirectThatLeavesAndComesBackCarriesNoKeyOnTheLastHop(t *testing.T) {
	routes := map[string][]lkReply{}
	api := newLkServer(t, routes)
	storage := newLkServer(t, map[string][]lkReply{
		lkSigned: one(lkReply{status: 302, headers: map[string]string{"Location": api.URL + lkOwnP + "?back=1"}}),
	})
	routes[lkLink] = one(lkOwnReady(api, nil))
	routes[lkOwn] = []lkReply{
		{status: 302, headers: map[string]string{"Location": storage.URL + lkSignedP + "?" + lkQuery}},
		{status: 200, body: lkLinkCSV},
	}
	ds, _ := lkDataset(t, api)

	if err := ds.Download(context.Background(), filepath.Join(t.TempDir(), "x.csv"), "csv"); err != nil {
		t.Fatal(err)
	}

	hops := api.all(lkOwn)
	if len(hops) != 2 {
		t.Fatalf("hops = %d", len(hops))
	}
	if hops[0].header.Get("X-API-Key") != lkKey {
		t.Errorf("first hop lost the key")
	}
	if v, ok := hops[1].header["X-Api-Key"]; ok {
		t.Errorf("the hop back on the API origin carried the key: %v", v)
	}
}
