package application

import "context"

// archiveRemote 保存活动与对象索引快照，国内对象保留稳定 key 供历史授权读取。
func (a *App) archiveRemote(ctx context.Context, activity Activity, reason, actor string) (string, error) {
	data, err := a.Export(ctx, activity.ID)
	if err != nil {
		return "", err
	}
	archiveID := newID("archive")
	manifest := map[string]any{"activity": data, "archiveId": archiveID, "storage": "REMOTE", "state": "INDEXED"}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE activities SET archived_at=?,state_version=state_version+1 WHERE id=? AND state_version=? AND status='ENDED'`, now(), activity.ID, activity.StateVersion)
	if err != nil {
		return "", err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		return "", versionConflict()
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO archive_records(id,activity_id,path,manifest,created_at)VALUES(?,?,?,?,?)`, archiveID, activity.ID, "remote/"+activity.ID+"/"+archiveID, encode(manifest), now()); err != nil {
		return "", err
	}
	if err := recordAction(ctx, tx, actor, "ARCHIVE", activity.ID, activity.StateVersion+1, reason); err != nil {
		return "", err
	}
	return archiveID, tx.Commit()
}
