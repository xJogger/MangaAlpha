package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestAdminLibraryRegroupAndUnionLayerValidation(t *testing.T) {
	f := newV33HTTPFixture(t, false, false)
	f.library(t, "primary", "Primary", true)
	f.library(t, "backup", "Backup", true)
	f.library(t, "legacy", "Legacy", true)
	f.book(t, "primary", "p", "primary-book", false)
	f.book(t, "backup", "b", "backup-book", false)
	f.book(t, "legacy", "l", "legacy-book", false)
	f.exec(t, `UPDATE series SET relative_path='Primary/Dir' WHERE id='p'`)
	f.exec(t, `UPDATE series SET relative_path='Backup/Dir' WHERE id='b'`)
	f.exec(t, `UPDATE books SET parent_cid='' WHERE id='legacy-book'`)

	const primary = "/admin/api/libraries/primary"
	const legacy = "/admin/api/libraries/legacy"
	toggle := `{"oneShot":true}`
	f.exec(t, `INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at) VALUES('queued','primary','queued','manual','time')`)
	rec := f.request(t, "owner", http.MethodPut, primary, toggle, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "SCAN_ACTIVE") {
		t.Fatalf("unexpected error %s", rec.Body)
	}
	f.exec(t, `UPDATE scan_runs SET status='canceled' WHERE id='queued'`)
	primaryPub, err := f.store.PublicLibraryID(t.Context(), "primary")
	if err != nil {
		t.Fatal(err)
	}
	rec = f.request(t, "owner", http.MethodPut, primary, toggle, http.StatusOK)
	resp := decodeV33[libraryUpdateResponse](t, rec)
	if resp.ID != primaryPub || !resp.OneShot || !resp.Regrouped || resp.RegroupMovedBooks != 1 || resp.RegroupNeedsRescan {
		t.Fatalf("independent library = %+v", resp)
	}
	rec = f.request(t, "owner", http.MethodPut, legacy, toggle, http.StatusOK)
	resp = decodeV33[libraryUpdateResponse](t, rec)
	if !resp.OneShot || resp.Regrouped || !resp.RegroupNeedsRescan {
		t.Fatalf("legacy library = %+v", resp)
	}
	const unionBody = `{"name":"Union","providerType":"union","memberLibraryIds":["primary","backup"]}`
	f.request(t, "owner", http.MethodPost, "/admin/api/libraries", unionBody, http.StatusBadRequest)
	union, _, err := f.store.CreateUnionLibrary(t.Context(), "Union", true, []string{"backup"})
	if err != nil {
		t.Fatal(err)
	}
	const newMembers = `{"memberLibraryIds":["backup","primary"]}`
	unionPath := "/admin/api/libraries/" + union.ID
	f.request(t, "owner", http.MethodPut, unionPath, newMembers, http.StatusBadRequest)
	rec = f.request(t, "owner", http.MethodPut, "/admin/api/libraries/backup", toggle, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), "INVALID_LIBRARY") || !strings.Contains(rec.Body.String(), "所属联合库统一管理") {
		t.Fatalf("unexpected member edit response %s", rec.Body)
	}
	f.request(t, "owner", http.MethodPatch, "/api/agent/v1/libraries/backup", toggle, http.StatusBadRequest)

	const newRule = `{"oneShot":true,"oneshotsDirectory":"Short","memberLibraryIds":["backup","primary"]}`
	f.exec(t, `UPDATE scan_runs SET status='running' WHERE id='queued'`)
	rec = f.request(t, "owner", http.MethodPut, unionPath, newRule, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "SCAN_ACTIVE") {
		t.Fatalf("unexpected member scan error %s", rec.Body)
	}
	f.exec(t, `UPDATE scan_runs SET status='canceled' WHERE id='queued'`)
	rec = f.request(t, "owner", http.MethodPut, unionPath, newRule, http.StatusOK)
	resp = decodeV33[libraryUpdateResponse](t, rec)
	if !resp.OneShot || resp.OneshotsDirectory != "Short" || !resp.Regrouped || resp.RegroupMovedBooks != 1 ||
		len(resp.UnionLayers) != 2 || resp.SeriesCount != 2 || resp.BookCount != 2 {
		t.Fatalf("updated union = %+v", resp)
	}
	for _, memberID := range []string{"primary", "backup"} {
		lib, err := f.store.LibraryBasic(t.Context(), memberID)
		if err != nil || !lib.OneShot || lib.OneshotsDirectory != "Short" || lib.UnionParentID != union.ID {
			t.Fatalf("updated member = %+v, %v", lib, err)
		}
	}
}

func TestKomgaBatchAppendReadListsIsAtomicAndScoped(t *testing.T) {
	f := newV33HTTPFixture(t, false, false)
	f.library(t, "visible", "Visible", true)
	f.library(t, "personal-hidden", "Personal hidden", true)
	f.library(t, "disabled", "Disabled", false)
	f.library(t, "private", "Private", true)
	for _, book := range []string{"a", "b", "c", "d"} {
		f.book(t, "visible", "series", book, false)
	}
	f.book(t, "personal-hidden", "hidden-series", "hidden-book", false)
	f.book(t, "disabled", "disabled-series", "disabled-book", false)
	f.book(t, "private", "private-series", "private-book", false)
	f.book(t, "visible", "nsfw-series", "nsfw-book", false)
	f.exec(t, `INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('nsfw-series',1,'time')`)
	reader := f.user(t, "reader", true, "visible", "personal-hidden", "disabled")
	unassigned := f.user(t, "unassigned", false)
	if _, err := f.store.SetUserHiddenLibraries(t.Context(), reader.ID, []string{"personal-hidden"}); err != nil {
		t.Fatal(err)
	}
	for _, list := range []struct{ id, user, name string }{
		{"first", reader.ID, "First"}, {"second", reader.ID, "Second"},
		{"owner-list", database.PrimaryAdminUserID, "Owner"}, {"unassigned-list", unassigned.ID, "Unassigned"},
	} {
		f.exec(t, `INSERT INTO readlists(id,user_id,name,created_at,updated_at) VALUES(?,?,?,'original','original')`, list.id, list.user, list.name)
	}
	f.exec(t, `
INSERT INTO readlist_books(readlist_id,book_id,position) VALUES
 ('first','a',2),('first','hidden-book',7),('first','disabled-book',12),
 ('first','private-book',15),('first','nsfw-book',18),('second','b',4)`)

	const path = "/api/v1/readlists/batch-append"
	const req = `{"readlistIds":["first","second","first"],"bookIds":["b","a","b","c"]}`
	f.request(t, "", http.MethodPost, path, req, http.StatusUnauthorized)
	f.request(t, "reader", http.MethodPost, path, `{"readlistIds":["first","owner-list"],"bookIds":["d"]}`, http.StatusNotFound)
	f.request(t, "reader", http.MethodPost, path, `{"readlistIds":["first","missing-list"],"bookIds":["d"]}`, http.StatusNotFound)
	for _, invalid := range []string{"missing-book", "nsfw-book", "hidden-book", "disabled-book", "private-book"} {
		request := fmt.Sprintf(`{"readlistIds":["first","second"],"bookIds":["d","%s"]}`, invalid)
		f.request(t, "reader", http.MethodPost, path, request, http.StatusBadRequest)
	}
	f.request(t, "owner", http.MethodPost, path, req, http.StatusNotFound)
	f.request(t, "unassigned", http.MethodPost, path, `{"readlistIds":["unassigned-list"],"bookIds":["a"]}`, http.StatusBadRequest)
	f.request(t, "reader", http.MethodPost, path, `{"readlistIds":["first"],"bookIds":[]}`, http.StatusBadRequest)
	f.request(t, "reader", http.MethodPost, path, `{"readlistIds":[],"bookIds":["a"]}`, http.StatusBadRequest)
	for _, counts := range [][2]int{{101, 1}, {1, 501}} {
		payload := struct{ ReadlistIDs, BookIDs []string }{make([]string, counts[0]), make([]string, counts[1])}
		for i := range payload.ReadlistIDs {
			payload.ReadlistIDs[i] = "first"
		}
		for i := range payload.BookIDs {
			payload.BookIDs[i] = "a"
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		f.request(t, "reader", http.MethodPost, path, string(body), http.StatusBadRequest)
	}
	var count int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM readlist_books`).Scan(&count); err != nil || count != 6 {
		t.Fatalf("invalid append changed membership: %d, %v", count, err)
	}

	assertResults := func(req string, want []database.ReadListAppendResult) {
		t.Helper()
		res := f.request(t, "reader", http.MethodPost, path, req, http.StatusOK)
		got := decodeV33[struct {
			Updated []database.ReadListAppendResult
		}](t, res).Updated
		if !slices.Equal(got, want) {
			t.Fatalf("batch result = %+v, want %+v", got, want)
		}
	}
	assertResults(req, []database.ReadListAppendResult{
		{ID: "first", Name: "First", AddedCount: 2, SkippedCount: 1, TotalBooks: 3},
		{ID: "second", Name: "Second", AddedCount: 2, SkippedCount: 1, TotalBooks: 3},
	})
	assertResults(req, []database.ReadListAppendResult{
		{ID: "first", Name: "First", SkippedCount: 3, TotalBooks: 3},
		{ID: "second", Name: "Second", SkippedCount: 3, TotalBooks: 3},
	})
	rows, err := f.store.DB().Query(`SELECT readlist_id,book_id,position FROM readlist_books ORDER BY readlist_id,position`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var positions []string
	for rows.Next() {
		var list, book string
		var position int
		if err := rows.Scan(&list, &book, &position); err != nil {
			t.Fatal(err)
		}
		positions = append(positions, fmt.Sprintf("%s/%s/%d", list, book, position))
	}
	want := []string{"first/a/2", "first/hidden-book/7", "first/disabled-book/12", "first/private-book/15", "first/nsfw-book/18",
		"first/b/19", "first/c/20", "second/b/4", "second/a/5", "second/c/6"}
	if err := rows.Err(); err != nil || !slices.Equal(positions, want) {
		t.Fatalf("member positions = %v, %v", positions, err)
	}
	f.exec(t, `CREATE TRIGGER test_readlist_failure BEFORE INSERT ON readlist_books
WHEN NEW.readlist_id='second' BEGIN SELECT RAISE(ABORT,'fixture failure'); END`)
	f.request(t, "reader", http.MethodPost, path, `{"readlistIds":["first","second"],"bookIds":["d"]}`, http.StatusInternalServerError)
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM readlist_books WHERE book_id='d'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("write failure left partial append: %d, %v", count, err)
	}
	f.request(t, "owner", http.MethodPost, path, `{"readlistIds":["owner-list"],"bookIds":["d"]}`, http.StatusOK)
}
