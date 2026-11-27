package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ai-gallery/backend/internal/media"
)

type MigrationReport struct {
	Uploaded int `json:"uploaded"`
	Indexed  int `json:"indexed"`
	Archived int `json:"archived"`
}

// MigrateMedia 幂等上传旧原图、事务切换业务索引，再把本地图片集移动到归档目录。
// 调用前停止业务服务；中断后再次运行会沿持久化的 UPLOADED/INDEXED 状态恢复。
func (a *App) MigrateMedia(ctx context.Context, archiveLocal bool) (MigrationReport, error) {
	var report MigrationReport
	if a.options.Node == nil {
		return report, problem(409, "NODE_NOT_CONFIGURED", "请配置国内图片节点")
	}
	var leased int
	if err := a.DB.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE lease_until>?`, now()).Scan(&leased); err != nil {
		return report, err
	}
	if leased > 0 {
		return report, problem(409, "MIGRATION_BUSY", "请停止业务服务后迁移图片")
	}
	// 优先收尾已经提交索引的归档，覆盖文件移动后进程中断的检查点。
	if archiveLocal {
		count, err := a.archiveMigratedLocal(ctx)
		report.Archived = count
		if err != nil {
			return report, err
		}
	}
	assets := map[string]media.Asset{}
	rows, err := a.DB.QueryContext(ctx, `SELECT asset_json FROM artworks`)
	if err != nil {
		return report, err
	}
	for rows.Next() {
		var raw string
		var asset media.Asset
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return report, err
		}
		if err := json.Unmarshal([]byte(raw), &asset); err != nil {
			rows.Close()
			return report, err
		}
		if asset.RemoteID == "" {
			assets[asset.ID] = asset
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return report, err
	}
	pool, err := a.Media.ListPool(ctx)
	if err != nil {
		return report, err
	}
	poolReviews := map[string]media.PoolReview{}
	for _, item := range pool {
		assets[item.Asset.ID] = item.Asset
		poolReviews[item.Asset.ID] = item.Review
	}
	for _, old := range assets {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		var raw string
		err := a.DB.QueryRowContext(ctx, `SELECT asset_json FROM media_migrations WHERE local_asset_id=?`, old.ID).Scan(&raw)
		var asset media.Asset
		if errors.Is(err, sql.ErrNoRows) {
			path, err := a.Media.Path(old.OriginalPath)
			if err != nil {
				return report, err
			}
			file, err := os.Open(path)
			if err != nil {
				return report, err
			}
			remote, uploadErr := a.options.Node.Upload(ctx, "legacy_"+old.ID, "MIGRATION", "", file)
			file.Close()
			if uploadErr != nil {
				return report, remoteProblem(uploadErr)
			}
			asset, err = remoteAsset(remote.ID, &remote.Manifest, remote.CreatedAt)
			if err != nil {
				return report, err
			}
			if asset.SHA256 != old.SHA256 {
				return report, problem(502, "MIGRATION_HASH_MISMATCH", "迁移对象原图摘要不一致")
			}
			_, err = a.DB.ExecContext(ctx, `INSERT INTO media_migrations(local_asset_id,remote_asset_id,state,asset_json,local_asset_json,updated_at)VALUES(?,?,'UPLOADED',?,?,?)`, old.ID, asset.RemoteID, encode(asset), encode(old), now())
			if err != nil {
				return report, err
			}
			report.Uploaded++
		} else if err != nil {
			return report, err
		} else if err = json.Unmarshal([]byte(raw), &asset); err != nil {
			return report, err
		}
		tx, err := a.DB.BeginTx(ctx, nil)
		if err != nil {
			return report, err
		}
		// 原asset_json作为乐观锁，恢复和并发运行不会替换另一份内容。
		_, err = tx.ExecContext(ctx, `UPDATE artworks SET asset_json=? WHERE json_extract(asset_json,'$.id')=? AND COALESCE(json_extract(asset_json,'$.remoteId'),'')=''`, encode(asset), old.ID)
		if err == nil {
			_, err = tx.ExecContext(ctx, `UPDATE publication_events SET payload=json_set(payload,'$.mediaMode','remote','$.originalUrl','/api/artworks/'||artwork_id||'/image?variant=original&download=1') WHERE artwork_id IN (SELECT id FROM artworks WHERE json_extract(asset_json,'$.remoteId')=?) AND type IN ('artwork:published','artwork:reveal')`, asset.RemoteID)
		}
		if err == nil {
			if review, ok := poolReviews[old.ID]; ok {
				_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO remote_media(id,kind,asset_json,review_json,created_at)VALUES(?,'POOL',?,?,?)`, asset.ID, encode(asset), encode(review), now())
			}
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, `UPDATE media_migrations SET state='INDEXED',updated_at=? WHERE local_asset_id=? AND state='UPLOADED'`, now(), old.ID)
		}
		if err != nil {
			tx.Rollback()
			return report, err
		}
		if err = tx.Commit(); err != nil {
			return report, err
		}
		report.Indexed++
	}
	if archiveLocal {
		count, err := a.archiveMigratedLocal(ctx)
		report.Archived += count
		if err != nil {
			return report, err
		}
	}
	return report, nil
}

func (a *App) archiveMigratedLocal(ctx context.Context) (int, error) {
	rows, err := a.DB.QueryContext(ctx, `SELECT local_asset_id,local_asset_json FROM media_migrations WHERE state='INDEXED'`)
	if err != nil {
		return 0, err
	}
	items := []media.Asset{}
	for rows.Next() {
		var id, raw string
		var old media.Asset
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return 0, err
		}
		if err := json.Unmarshal([]byte(raw), &old); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, old)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	count := 0
	root, err := filepath.Abs(a.Media.Root)
	if err != nil {
		return 0, err
	}
	for _, old := range items {
		// 归档目标和源目录都必须仍处在本媒体根目录内。
		source := filepath.Join(root, filepath.FromSlash(filepath.Dir(old.OriginalPath)))
		relative, err := filepath.Rel(root, source)
		if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return count, errors.New("invalid migration source")
		}
		targetRoot := filepath.Join(root, ".deletedfiles", "migrated")
		if err := os.MkdirAll(targetRoot, 0700); err != nil {
			return count, err
		}
		target := filepath.Join(targetRoot, old.ID)
		if _, err := os.Stat(source); err == nil {
			if _, err := os.Stat(target); err == nil {
				target += "-" + time.Now().UTC().Format("20060102150405.000000000")
			}
			if err := os.Rename(source, target); err != nil {
				return count, err
			}
		} else if !os.IsNotExist(err) {
			return count, err
		}
		poolPath := filepath.Join(root, "pool", old.ID+".json")
		if _, err := os.Stat(poolPath); err == nil {
			target := filepath.Join(targetRoot, "pool-"+old.ID+"-"+time.Now().UTC().Format("20060102150405.000000000")+".json")
			if err := os.Rename(poolPath, target); err != nil {
				return count, err
			}
		}
		if _, err := a.DB.ExecContext(ctx, `UPDATE media_migrations SET state='ARCHIVED',updated_at=? WHERE local_asset_id=? AND state='INDEXED'`, now(), old.ID); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}
