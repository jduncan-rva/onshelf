package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
)

func TestRESTUpNext(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	call := func(key, method, path string, body any, code int) upNextResult {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		req, err := http.NewRequest(method, f.url+path, &buf)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		res, b := f.do(req)
		if res.StatusCode != code {
			t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, b)
		}
		var out upNextResult
		if code == 200 {
			if err := json.Unmarshal(b, &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	path := "/api/v1/up-next"
	call(f.memberKey, "POST", path, map[string]any{"work_id": f.workB}, 404)
	call(f.adminKey, "POST", path, map[string]any{"work_id": f.workA, "user_id": "other"}, 400)
	out := call(f.adminKey, "POST", path, map[string]any{"work_id": f.workA}, 200)
	if out.Total != 1 || out.Works[0].ID != f.workA {
		t.Fatalf("add: %+v", out)
	}
	out = call(f.adminKey, "POST", path, map[string]any{"work_id": f.workB, "position": 1}, 200)
	if out.Total != 2 || out.Works[0].ID != f.workB {
		t.Fatalf("insert: %+v", out)
	}
	out = call(f.memberKey, "GET", path, nil, 200)
	if out.Total != 0 || len(out.Works) != 0 {
		t.Fatalf("leak: %+v", out)
	}
	call(f.memberKey, "DELETE", path+"/"+f.workA, nil, 404)
	call(f.adminKey, "PUT", path+"/order", map[string]any{"work_ids": []string{f.workA}}, 400)
	out = call(f.adminKey, "PUT", path+"/order", map[string]any{"work_ids": []string{f.workA, f.workB}}, 200)
	if out.Works[0].ID != f.workA {
		t.Fatalf("order: %+v", out)
	}
	call(f.adminKey, "DELETE", path+"/"+f.workA, nil, 204)
	out = call(f.adminKey, "GET", path, nil, 200)
	if out.Total != 1 || out.Works[0].UpNextPosition == nil || *out.Works[0].UpNextPosition != 1 {
		t.Fatalf("compact: %+v", out)
	}

	// Stale same-size reorder: snapshot a valid order, swap one queued work
	// for another (length unchanged), then submit the old snapshot.
	workC := f.createWork(map[string]any{"title": "Parable of the Sower", "authors": []string{"Octavia E. Butler"}})
	call(f.adminKey, "POST", path, map[string]any{"work_id": f.workA}, 200)
	call(f.adminKey, "PUT", path+"/order", map[string]any{"work_ids": []string{f.workB, f.workA}}, 200)
	snapshot := []string{f.workB, f.workA}
	call(f.adminKey, "DELETE", path+"/"+f.workB, nil, 204)
	call(f.adminKey, "POST", path, map[string]any{"work_id": workC}, 200)
	before := call(f.adminKey, "GET", path, nil, 200)
	call(f.adminKey, "PUT", path+"/order", map[string]any{"work_ids": snapshot}, 400)
	after := call(f.adminKey, "GET", path, nil, 200)
	if after.Total != 2 || len(after.Works) != 2 {
		t.Fatalf("stale reorder changed membership: %+v", after)
	}
	for i := range after.Works {
		if after.Works[i].ID != before.Works[i].ID || *after.Works[i].UpNextPosition != *before.Works[i].UpNextPosition {
			t.Fatalf("stale reorder changed order: before %+v after %+v", before, after)
		}
	}
	if after.Works[0].ID != f.workA || after.Works[1].ID != workC {
		t.Fatalf("unexpected queue after stale reorder: %+v", after)
	}
}
