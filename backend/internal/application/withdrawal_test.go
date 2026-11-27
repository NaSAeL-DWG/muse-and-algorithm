package application

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func requireWithdrawalReason(t *testing.T, job Job, expected string) {
	t.Helper()
	raw, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	var response map[string]json.RawMessage
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	value, exists := response["withdrawalReason"]
	if expected == "" {
		if exists {
			t.Fatalf("当前作品状态应省略撤展原因，实际 %s", value)
		}
		return
	}
	var actual string
	if !exists || json.Unmarshal(value, &actual) != nil || actual != expected {
		t.Fatalf("撤展原因应为 %q，实际 %s", expected, value)
	}
}

func TestJobWithdrawalReasonTracksCurrentArtworkState(t *testing.T) {
	a, input, session := fullFixture(t)
	ctx := context.Background()
	id, err := a.Submit(ctx, session, "withdrawal-history", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, a, id)
	art := *job.Artwork
	originalReason := job.Reason
	requireWithdrawalReason(t, job, "")

	for index, reason := range []string{"画面包含需要移除的个人信息", "题跋包含活动推广广告"} {
		art, err = a.ManageArtwork(ctx, art.ID, "withdraw", reason, "", art.StateVersion, "admin")
		if err != nil {
			t.Fatal(err)
		}
		for _, admin := range []bool{false, true} {
			view, err := a.Job(ctx, id, session.Hash, admin)
			if err != nil {
				t.Fatal(err)
			}
			requireWithdrawalReason(t, view, reason)
			if view.Reason != originalReason || view.ArtworkStatus != "WITHDRAWN" {
				t.Fatal("撤展说明应独立于任务处理说明")
			}
			if !admin && view.Artwork != nil {
				t.Fatal("向作者说明撤展原因时应继续隐藏撤展图片")
			}
			items, _, err := a.Jobs(ctx, input.ActivityID, "", "", session.Hash, admin)
			if err != nil || len(items) != 1 {
				t.Fatalf("创作记录查询失败: %v，数量 %d", err, len(items))
			}
			requireWithdrawalReason(t, items[0], reason)
		}
		if index == 0 {
			art, err = a.ManageArtwork(ctx, art.ID, "restore", "确认信息已获授权，恢复展示", "", art.StateVersion, "admin")
			if err != nil {
				t.Fatal(err)
			}
			for _, admin := range []bool{false, true} {
				view, err := a.Job(ctx, id, session.Hash, admin)
				if err != nil {
					t.Fatal(err)
				}
				requireWithdrawalReason(t, view, "")
				items, _, err := a.Jobs(ctx, input.ActivityID, "", "", session.Hash, admin)
				if err != nil || len(items) != 1 {
					t.Fatalf("恢复后的创作记录查询失败: %v", err)
				}
				requireWithdrawalReason(t, items[0], "")
			}
		}
	}
}

func TestJobWithdrawalReasonMatchesArtworkVersionAndStaysPrivate(t *testing.T) {
	a, input, session := fullFixture(t)
	ctx := context.Background()
	id, err := a.Submit(ctx, session, "withdrawal-private", input)
	if err != nil {
		t.Fatal(err)
	}
	job := runSubmitted(t, a, id)
	art := *job.Artwork
	reason := "当前撤展原因包含作者需要知道的说明"
	art, err = a.ManageArtwork(ctx, art.ID, "withdraw", reason, "", art.StateVersion, "admin")
	if err != nil {
		t.Fatal(err)
	}
	// 操作记录共用目标编号，读取原因时需同时匹配动作与当前作品版本。
	for _, action := range []struct {
		kind    string
		version int64
	}{
		{"WITHDRAW", art.StateVersion - 1},
		{"RESTORE", art.StateVersion},
	} {
		if _, err := a.DB.Exec(`INSERT INTO admin_actions(actor,action,target_id,target_version,reason,created_at) VALUES(?,?,?,?,?,?)`, "admin", action.kind, art.ID, action.version, "其他操作的说明", now()); err != nil {
			t.Fatal(err)
		}
	}
	owner, err := a.Job(ctx, id, session.Hash, false)
	if err != nil {
		t.Fatal(err)
	}
	requireWithdrawalReason(t, owner, reason)
	_, other, err := a.Session(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Job(ctx, id, other.Hash, false)
	requireAPI(t, err, "NOT_FOUND")
	items, _, err := a.Jobs(ctx, input.ActivityID, "", "", other.Hash, false)
	if err != nil || len(items) != 0 {
		t.Fatal("其他会话获得了作者的创作记录")
	}
	_, err = a.Artwork(ctx, art.ID, false)
	requireAPI(t, err, "NOT_FOUND")
	publicItems, _, err := a.Artworks(ctx, input.ActivityID, "", "", false)
	if err != nil || len(publicItems) != 0 {
		t.Fatal("撤展作品仍在公开画廊")
	}
	for _, cursor := range []string{"", "0"} {
		sync, err := a.Sync(ctx, input.ActivityID, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if raw := encode(sync); strings.Contains(raw, reason) || strings.Contains(raw, "withdrawalReason") {
			t.Fatal("撤展原因进入了公开快照或事件")
		}
	}
}
