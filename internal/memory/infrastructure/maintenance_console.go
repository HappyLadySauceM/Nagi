package infrastructure

import (
	"context"
	"encoding/json"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
)

const visibleDreamJobScope = `EXISTS(
 SELECT 1 FROM (SELECT CASE WHEN left(j.scope_kind,8)='profile_' THEN substring(j.scope_kind FROM 9) ELSE j.scope_kind END AS scope_kind) source
 LEFT JOIN scope_policies direct ON direct.bot_id=j.bot_id AND direct.scope_type=source.scope_kind AND direct.scope_id=j.scope_id
 LEFT JOIN scope_policies template ON template.bot_id=j.bot_id AND template.scope_type=source.scope_kind AND template.scope_id=0
 WHERE COALESCE(direct.enabled,template.enabled,false) AND COALESCE(direct.store_messages,template.store_messages,false)
 AND COALESCE(direct.allow_memory_read,template.allow_memory_read,false)
 AND COALESCE(direct.allow_memory_write,template.allow_memory_write,false)
 AND COALESCE(direct.reply_mode,template.reply_mode,'observe_only')<>'observe_only'
)`

func (r *Repo) ListMaintenanceJobs(ctx context.Context, botID int64, status string, page, limit int) ([]contracts.MaintenanceJob, int, error) {
	var total int
	const where = ` WHERE bot_id=$1 AND ($2='' OR status=$2) AND ` + visibleDreamJobScope
	if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM memory_maintenance_jobs j`+where, botID, status).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.pool.Query(ctx, `SELECT id::text,regexp_replace(scope_kind,'^profile_',''),scope_id,trigger_kind,status,items_examined,items_changed,
 action_counts,reserved_tokens,input_tokens,output_tokens,error_code,created_at,finished_at,retried_at FROM memory_maintenance_jobs j`+where+`
 ORDER BY created_at DESC,id LIMIT $3 OFFSET $4`, botID, status, limit, (page-1)*limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := []contracts.MaintenanceJob{}
	for rows.Next() {
		var item contracts.MaintenanceJob
		var raw []byte
		if err := rows.Scan(&item.ID, &item.ScopeKind, &item.ScopeID, &item.TriggerKind, &item.Status,
			&item.ItemsExamined, &item.ItemsChanged, &raw, &item.TokenUpperBound, &item.InputTokens, &item.OutputTokens, &item.ErrorCode, &item.CreatedAt, &item.FinishedAt, &item.RetriedAt); err != nil {
			return nil, 0, err
		}
		if err := json.Unmarshal(raw, &item.ActionCounts); err != nil {
			return nil, 0, err
		}
		if len(item.ActionCounts) == 1 {
			for operation := range item.ActionCounts {
				item.Operation = operation
			}
		}
		items = append(items, item)
	}
	return items, total, rows.Err()
}

func (r *Repo) RetryMaintenanceJob(ctx context.Context, botID int64, id string) (bool, error) {
	result, err := r.pool.Exec(ctx, `
 WITH marked AS (
   UPDATE memory_maintenance_jobs j SET retried_at=clock_timestamp()
   WHERE j.id=$1 AND j.bot_id=$2 AND j.status='failed' AND j.retried_at IS NULL AND `+visibleDreamJobScope+`
   AND EXISTS(SELECT 1 FROM memory_maintenance_runs active WHERE active.id=j.run_id AND active.claim IS NULL)
   AND NOT EXISTS(SELECT 1 FROM memory_maintenance_jobs newer WHERE newer.run_id=j.run_id AND newer.created_at>j.created_at)
   RETURNING j.run_id
 )
 UPDATE memory_maintenance_runs r SET next_review_at=clock_timestamp(),requested_trigger='retry' FROM marked WHERE r.id=marked.run_id`, id, botID)
	if err != nil {
		return false, err
	}
	return result.RowsAffected() == 1, nil
}

func (r *Repo) ListMemoryEvents(ctx context.Context, botID int64, id string, page, limit int) ([]contracts.MemoryEvent, int, bool, error) {
	ref := func(alias string) string {
		return `EXISTS(SELECT 1 FROM memories m WHERE m.memory_id=` + alias + ` AND m.bot_id=$1 AND m.status<>'deleted'
 AND (m.expires_at IS NULL OR m.expires_at>statement_timestamp()) AND (
  (m.visibility='group' AND ` + groupMemorySourceAllowed("m") + ` AND EXISTS(
    SELECT 1 FROM (SELECT c.bot_id,c.target_id group_id FROM conversations c WHERE c.bot_id=m.bot_id AND c.kind='group' AND c.target_id::text=m.owner_key) g
    ` + groupMaintenancePolicies + ` WHERE ` + groupMaintenanceReadable + `))
  OR (m.visibility IN ('conversation','private_user') AND EXISTS(
    SELECT 1 FROM messages s JOIN conversations c ON c.id=s.conversation_id AND c.bot_id=s.bot_id
    LEFT JOIN scope_policies direct ON direct.bot_id=c.bot_id AND direct.scope_type=c.kind AND direct.scope_id=c.target_id
    LEFT JOIN scope_policies template ON template.bot_id=c.bot_id AND template.scope_type=c.kind AND template.scope_id=0
    WHERE s.id=m.source_message_id AND s.bot_id=m.bot_id AND c.id=m.source_conversation_id
    AND COALESCE(direct.enabled,template.enabled,false) AND COALESCE(direct.store_messages,template.store_messages,false)
    AND COALESCE(direct.allow_memory_read,template.allow_memory_read,false))
    AND ` + localExtractionSourceAllowed("m") + `
    AND (m.fact_key IS NULL OR ` + factSupportPredicate("m", "", "") + `))
 ))`
	}
	var found bool
	if err := r.pool.QueryRow(ctx, "SELECT "+ref("$2::uuid"), botID, id).Scan(&found); err != nil || !found {
		return nil, 0, found, err
	}
	base := `WITH relevant AS (
 SELECT id, memory_id,related_memory_id,operation,created_at FROM memory_events e
 WHERE bot_id=$1 AND (memory_id=$2 OR related_memory_id=$2)
 UNION ALL
 SELECT replacement_id,old_memory_id,new_memory_id,'CORRECT',created_at FROM memory_replacements
 WHERE bot_id=$1 AND reason='profile_correction' AND (old_memory_id=$2 OR new_memory_id=$2)
 ), visible AS (
 SELECT id,$2::uuid memory_id,CASE WHEN memory_id=$2 THEN related_memory_id ELSE memory_id END related,
   operation,created_at FROM relevant WHERE ` + ref("$2::uuid") + `
 ) `
	var total int
	if err := r.pool.QueryRow(ctx, base+"SELECT count(*) FROM visible", botID, id).Scan(&total); err != nil {
		return nil, 0, true, err
	}
	rows, err := r.pool.Query(ctx, base+`SELECT id::text,memory_id::text,
 CASE WHEN related IS NOT NULL AND `+ref("visible.related")+` THEN related::text ELSE '' END,
 operation,created_at FROM visible ORDER BY created_at DESC,id LIMIT $3 OFFSET $4`, botID, id, limit, (page-1)*limit)
	if err != nil {
		return nil, 0, true, err
	}
	defer rows.Close()
	items := []contracts.MemoryEvent{}
	for rows.Next() {
		var item contracts.MemoryEvent
		if err := rows.Scan(&item.ID, &item.MemoryID, &item.RelatedMemoryID, &item.Operation, &item.CreatedAt); err != nil {
			return nil, 0, true, err
		}
		items = append(items, item)
	}
	return items, total, true, rows.Err()
}
