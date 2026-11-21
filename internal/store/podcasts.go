package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/woyin/orangecast/internal/models"
)

// CreatePodcast 创建播客订阅。feed_url 全局唯一（单 Owner 实例，ADR-0007）。
func (s *Store) CreatePodcast(ctx context.Context, feedURL, title, description, imageURL string) (*models.Podcast, error) {
	id := uuid.NewString()
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO podcasts (id, feed_url, title, description, image_url) VALUES (?, ?, ?, ?, ?)`,
		id, feedURL, title, description, imageURL)
	if err != nil {
		return nil, fmt.Errorf("创建播客: %w", err)
	}
	return s.GetPodcastByID(ctx, id)
}

// GetPodcastByID 按 ID 查询单个播客订阅。
func (s *Store) GetPodcastByID(ctx context.Context, id string) (*models.Podcast, error) {
	p := &models.Podcast{}
	err := s.DB.QueryRowContext(ctx,
		`SELECT id, feed_url, title, COALESCE(description,''), COALESCE(image_url,''), last_fetched_at, created_at, ingestion_policy,ingestion_include_keywords,ingestion_exclude_keywords,COALESCE(processing_depth,'knowledge')
		 FROM podcasts WHERE id = ?`, id).
		Scan(&p.ID, &p.FeedURL, &p.Title, &p.Description, &p.ImageURL, &p.LastFetchedAt, &p.CreatedAt, &p.IngestionPolicy, &p.IngestionIncludeKeywords, &p.IngestionExcludeKeywords, &p.ProcessingDepth)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

// ListPodcasts 列出全部订阅。
func (s *Store) ListPodcasts(ctx context.Context) ([]*models.Podcast, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, feed_url, title, COALESCE(description,''), COALESCE(image_url,''), last_fetched_at, created_at, ingestion_policy,ingestion_include_keywords,ingestion_exclude_keywords,COALESCE(processing_depth,'knowledge')
		 FROM podcasts ORDER BY title`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.Podcast
	for rows.Next() {
		p := &models.Podcast{}
		if err := rows.Scan(&p.ID, &p.FeedURL, &p.Title, &p.Description, &p.ImageURL, &p.LastFetchedAt, &p.CreatedAt, &p.IngestionPolicy, &p.IngestionIncludeKeywords, &p.IngestionExcludeKeywords, &p.ProcessingDepth); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpdatePodcastFetched 记录刷新时间。
func (s *Store) UpdatePodcastFetched(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE podcasts SET last_fetched_at = datetime('now') WHERE id = ?`, id)
	return err
}

// SetPodcastIngestionPolicy changes how newly discovered episodes enter processing.
func (s *Store) SetPodcastIngestionPolicy(ctx context.Context, id string, policy models.IngestionPolicy) error {
	return s.SetPodcastIngestionPolicyWithFilters(ctx, id, policy, "", "")
}

// SetPodcastIngestionPolicyWithFilters persists a podcast's IngestionPolicy together with its Filtered-mode keywords.
func (s *Store) SetPodcastIngestionPolicyWithFilters(ctx context.Context, id string, policy models.IngestionPolicy, includeKeywords, excludeKeywords string) error {
	if policy != models.IngestionManual && policy != models.IngestionAllNew && policy != models.IngestionFiltered {
		return fmt.Errorf("invalid ingestion policy %q", policy)
	}
	includeKeywords, excludeKeywords = strings.TrimSpace(includeKeywords), strings.TrimSpace(excludeKeywords)
	if policy == models.IngestionFiltered && includeKeywords == "" && excludeKeywords == "" {
		return fmt.Errorf("filtered ingestion requires at least one include or exclude keyword")
	}
	result, err := s.DB.ExecContext(ctx, `UPDATE podcasts SET ingestion_policy=?,ingestion_include_keywords=?,ingestion_exclude_keywords=? WHERE id=?`, string(policy), includeKeywords, excludeKeywords, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// tableHasColumn 判断表是否已有指定列。用于识别 0095 之前的旧 schema，
// 让旧库仍可读取，而不是在 SQL 里吞掉 "no such column" 错误。
func (s *Store) tableHasColumn(ctx context.Context, table, column string) (bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, err
		}
		if strings.EqualFold(name, column) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// episodeChapterColumns 返回 episodes 表可用的章节列表达式。
// 旧 schema（迁移 0095 之前）没有章节列时返回空值常量，调用方据此跳过章节写入。
func (s *Store) episodeChapterColumns(ctx context.Context) (chaptersExpr, chaptersURLExpr string, hasChapters bool, err error) {
	hasChapters, err = s.tableHasColumn(ctx, "episodes", "chapters_json")
	if err != nil || !hasChapters {
		return "''", "''", false, err
	}
	hasURL, err := s.tableHasColumn(ctx, "episodes", "chapters_url")
	if err != nil {
		return "''", "''", false, err
	}
	if !hasURL {
		return "COALESCE(chapters_json,'[]')", "''", true, nil
	}
	return "COALESCE(chapters_json,'[]')", "COALESCE(chapters_url,'')", true, nil
}

// uploadImportColumns 返回 uploads 表可用的导入元数据列表达式。
func (s *Store) uploadImportColumns(ctx context.Context) (authorExpr, thumbExpr string, err error) {
	hasAuthor, err := s.tableHasColumn(ctx, "uploads", "author")
	if err != nil {
		return "''", "''", err
	}
	if !hasAuthor {
		return "''", "''", nil
	}
	hasThumb, err := s.tableHasColumn(ctx, "uploads", "thumbnail_url")
	if err != nil {
		return "''", "''", err
	}
	if !hasThumb {
		return "COALESCE(author,'')", "''", nil
	}
	return "COALESCE(author,'')", "COALESCE(thumbnail_url,'')", nil
}

// ListUnprocessedEpisodes returns candidates that a policy may elect to queue.
func (s *Store) ListUnprocessedEpisodes(ctx context.Context, podcastID string) ([]*models.Episode, error) {
	chaptersExpr, chaptersURLExpr, _, err := s.episodeChapterColumns(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, podcast_id, guid, title, COALESCE(description,''), audio_url, duration_seconds, published_at, `+chaptersExpr+`, `+chaptersURLExpr+`, processing_status, created_at
		 FROM episodes WHERE podcast_id=? AND processing_status='unprocessed' ORDER BY published_at DESC, created_at DESC`, podcastID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.Episode
	for rows.Next() {
		episode := &models.Episode{}
		var chaptersJSON string
		if err := rows.Scan(&episode.ID, &episode.PodcastID, &episode.GUID, &episode.Title, &episode.Description, &episode.AudioURL, &episode.DurationSeconds, &episode.PublishedAt, &chaptersJSON, &episode.ChaptersURL, &episode.ProcessingStatus, &episode.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(chaptersJSON), &episode.Chapters)
		out = append(out, episode)
	}
	return out, rows.Err()
}

// ListPodcastsForRefresh 按 last_fetched_at ASC 取一批用于 cron 刷新。
func (s *Store) ListPodcastsForRefresh(ctx context.Context, limit int) ([]*models.Podcast, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, feed_url, title, COALESCE(description,''), COALESCE(image_url,''), last_fetched_at, created_at, ingestion_policy,ingestion_include_keywords,ingestion_exclude_keywords,COALESCE(processing_depth,'knowledge')
		 FROM podcasts ORDER BY last_fetched_at IS NOT NULL, last_fetched_at ASC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.Podcast
	for rows.Next() {
		p := &models.Podcast{}
		if err := rows.Scan(&p.ID, &p.FeedURL, &p.Title, &p.Description, &p.ImageURL, &p.LastFetchedAt, &p.CreatedAt, &p.IngestionPolicy, &p.IngestionIncludeKeywords, &p.IngestionExcludeKeywords, &p.ProcessingDepth); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// MergeEpisodes 插入新 episode（按 guid 去重），返回新增数量。已存在的 guid 被忽略。
func (s *Store) MergeEpisodes(ctx context.Context, podcastID string, eps []models.Episode) (int, error) {
	if len(eps) == 0 {
		return 0, nil
	}
	hasChapters, err := s.tableHasColumn(ctx, "episodes", "chapters_json")
	if err != nil {
		return 0, err
	}
	hasChaptersURL := false
	if hasChapters {
		if hasChaptersURL, err = s.tableHasColumn(ctx, "episodes", "chapters_url"); err != nil {
			return 0, err
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	inserted := 0
	for _, e := range eps {
		e.ID = uuid.NewString()
		e.PodcastID = podcastID
		e.ProcessingStatus = models.StatusUnprocessed
		chaptersBytes, _ := json.Marshal(e.Chapters)
		if len(e.Chapters) == 0 {
			chaptersBytes = []byte("[]")
		}
		var err error
		switch {
		case hasChapters && hasChaptersURL:
			_, err = tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO episodes (id, podcast_id, guid, title, description, audio_url, duration_seconds, published_at, chapters_json, chapters_url, processing_status)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				e.ID, e.PodcastID, e.GUID, e.Title, e.Description, e.AudioURL, e.DurationSeconds, e.PublishedAt, string(chaptersBytes), e.ChaptersURL, string(e.ProcessingStatus))
		case hasChapters:
			_, err = tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO episodes (id, podcast_id, guid, title, description, audio_url, duration_seconds, published_at, chapters_json, processing_status)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				e.ID, e.PodcastID, e.GUID, e.Title, e.Description, e.AudioURL, e.DurationSeconds, e.PublishedAt, string(chaptersBytes), string(e.ProcessingStatus))
		default:
			// 旧 schema（迁移 0095 之前）没有章节列：仍按原列写入，不丢单集。
			_, err = tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO episodes (id, podcast_id, guid, title, description, audio_url, duration_seconds, published_at, processing_status)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				e.ID, e.PodcastID, e.GUID, e.Title, e.Description, e.AudioURL, e.DurationSeconds, e.PublishedAt, string(e.ProcessingStatus))
		}
		if err != nil {
			return inserted, fmt.Errorf("插入 episode: %w", err)
		}
		// INSERT OR IGNORE 无法直接判断是否插入；用 changes 间接统计。
		var changes int
		if err := tx.QueryRowContext(ctx, "SELECT changes()").Scan(&changes); err != nil {
			return inserted, err
		}
		inserted += changes
		if changes == 0 && hasChaptersURL && e.ChaptersURL != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE episodes SET chapters_url=?,chapters_json='[]' WHERE podcast_id=? AND guid=? AND chapters_url<>?`,
				e.ChaptersURL, podcastID, e.GUID, e.ChaptersURL); err != nil {
				return inserted, fmt.Errorf("更新章节地址: %w", err)
			}
		}
	}
	return inserted, tx.Commit()
}

// ListEpisodes 返回某播客下的全部单集。
func (s *Store) ListEpisodes(ctx context.Context, podcastID string) ([]*models.Episode, error) {
	chaptersExpr, chaptersURLExpr, _, err := s.episodeChapterColumns(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, podcast_id, guid, title, COALESCE(description,''), audio_url, duration_seconds, published_at, `+chaptersExpr+`, `+chaptersURLExpr+`, processing_status, created_at
		 FROM episodes WHERE podcast_id = ? ORDER BY published_at DESC`, podcastID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.Episode
	for rows.Next() {
		e := &models.Episode{}
		var chaptersJSON string
		if err := rows.Scan(&e.ID, &e.PodcastID, &e.GUID, &e.Title, &e.Description, &e.AudioURL, &e.DurationSeconds, &e.PublishedAt, &chaptersJSON, &e.ChaptersURL, &e.ProcessingStatus, &e.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(chaptersJSON), &e.Chapters)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListEpisodesMissingChapters 返回该播客下章节仍为空的单集（最多 limit 个）。
// 供 RSS 刷新时回补旧单集章节，避免每次刷新重复抓取外部章节 JSON。
func (s *Store) ListEpisodesMissingChapters(ctx context.Context, podcastID string, limit int) ([]*models.Episode, error) {
	if limit <= 0 {
		limit = 20
	}
	_, chaptersURLExpr, hasChapters, err := s.episodeChapterColumns(ctx)
	if err != nil {
		return nil, err
	}
	if !hasChapters {
		return nil, nil // 旧 schema 没有章节列：无从回补，也不报错
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, guid, COALESCE(description,''), COALESCE(duration_seconds,0), `+chaptersURLExpr+`
		 FROM episodes WHERE podcast_id = ? AND COALESCE(chapters_json,'[]') = '[]'
		 ORDER BY published_at DESC LIMIT ?`, podcastID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.Episode
	for rows.Next() {
		e := &models.Episode{PodcastID: podcastID}
		var duration int
		if err := rows.Scan(&e.ID, &e.GUID, &e.Description, &duration, &e.ChaptersURL); err != nil {
			return nil, err
		}
		e.DurationSeconds = &duration
		out = append(out, e)
	}
	return out, rows.Err()
}

// UpdateEpisodeChapters 写入单集的章节（节目方章节 JSON 或简介时间轴回退）。
func (s *Store) UpdateEpisodeChapters(ctx context.Context, episodeID string, chapters []models.ShownotesChapter) error {
	if len(chapters) == 0 {
		return nil
	}
	hasChapters, err := s.tableHasColumn(ctx, "episodes", "chapters_json")
	if err != nil {
		return err
	}
	if !hasChapters {
		return nil // 旧 schema 无章节列：不写入，也不隐藏其它错误
	}
	raw, err := json.Marshal(chapters)
	if err != nil {
		return err
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE episodes SET chapters_json=? WHERE id=?`, string(raw), episodeID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetEpisodeByID 按 ID 查询单个播客单集。
func (s *Store) GetEpisodeByID(ctx context.Context, id string) (*models.Episode, error) {
	e := &models.Episode{}
	var chaptersJSON string
	chaptersExpr, chaptersURLExpr, _, err := s.episodeChapterColumns(ctx)
	if err != nil {
		return nil, err
	}
	err = s.DB.QueryRowContext(ctx,
		`SELECT id, podcast_id, guid, title, COALESCE(description,''), audio_url, duration_seconds, published_at, `+chaptersExpr+`, `+chaptersURLExpr+`, processing_status, created_at
		 FROM episodes WHERE id = ?`, id).
		Scan(&e.ID, &e.PodcastID, &e.GUID, &e.Title, &e.Description, &e.AudioURL, &e.DurationSeconds, &e.PublishedAt, &chaptersJSON, &e.ChaptersURL, &e.ProcessingStatus, &e.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(chaptersJSON), &e.Chapters)
	return e, nil
}

// CreateUpload 记录手动上传的音频元数据（音频文件本身走临时落盘，不持久化）。
func (s *Store) CreateUpload(ctx context.Context, filename, contentType string, size int64) (*models.Upload, error) {
	u := &models.Upload{
		ID: uuid.NewString(), OriginalFilename: filename, ContentType: contentType, SizeBytes: size,
		ProcessingStatus: models.StatusUnprocessed,
	}
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO uploads (id, original_filename, content_type, size_bytes, processing_status)
		 VALUES (?, ?, ?, ?, ?)`,
		u.ID, u.OriginalFilename, u.ContentType, u.SizeBytes, string(u.ProcessingStatus))
	if err != nil {
		return nil, fmt.Errorf("创建 upload: %w", err)
	}
	return u, nil
}

// GetUploadByID 按 ID 查询单个手动上传。
func (s *Store) GetUploadByID(ctx context.Context, id string) (*models.Upload, error) {
	u := &models.Upload{}
	authorExpr, thumbExpr, err := s.uploadImportColumns(ctx)
	if err != nil {
		return nil, err
	}
	err = s.DB.QueryRowContext(ctx,
		`SELECT id, original_filename, content_type, size_bytes, duration_seconds, COALESCE(description,''), `+authorExpr+`, `+thumbExpr+`, COALESCE(source_url,''), processing_status, created_at
		 FROM uploads WHERE id = ?`, id).
		Scan(&u.ID, &u.OriginalFilename, &u.ContentType, &u.SizeBytes, &u.DurationSeconds, &u.Description, &u.Author, &u.ThumbnailURL, &u.SourceURL, &u.ProcessingStatus, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return u, nil
}

// UpdateUploadMeta 保存链接导入时附带的来源简介与原始链接。
func (s *Store) UpdateUploadMeta(ctx context.Context, id, description, sourceURL string) error {
	return s.UpdateUploadImportMeta(ctx, id, models.UploadImportMeta{Description: description, SourceURL: sourceURL})
}

// UpdateUploadImportMeta 保存链接导入时从原始来源取得的元数据：
// 作者、节目说明、封面与原始来源 URL。这些字段只来自来源本身，缺失时保持空值。
func (s *Store) UpdateUploadImportMeta(ctx context.Context, id string, meta models.UploadImportMeta) error {
	hasAuthor, err := s.tableHasColumn(ctx, "uploads", "author")
	if err != nil {
		return err
	}
	if !hasAuthor {
		return errors.New("uploads 表缺少 author 列，无法保存导入元数据：请先应用数据库迁移")
	}
	hasThumb, err := s.tableHasColumn(ctx, "uploads", "thumbnail_url")
	if err != nil {
		return err
	}
	var res sql.Result
	if hasThumb {
		res, err = s.DB.ExecContext(ctx,
			`UPDATE uploads SET description=?, author=?, thumbnail_url=?, source_url=? WHERE id=?`,
			strings.TrimSpace(meta.Description), strings.TrimSpace(meta.Author), strings.TrimSpace(meta.ThumbnailURL), strings.TrimSpace(meta.SourceURL), id)
	} else {
		res, err = s.DB.ExecContext(ctx,
			`UPDATE uploads SET description=?, author=?, source_url=? WHERE id=?`,
			strings.TrimSpace(meta.Description), strings.TrimSpace(meta.Author), strings.TrimSpace(meta.SourceURL), id)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteUpload 删除一条上传记录。仅用于导入流程在落盘失败时回滚，
// 不删除已存在的证据音频或处理历史。
func (s *Store) DeleteUpload(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM uploads WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListUploads 返回全部手动上传单。
func (s *Store) ListUploads(ctx context.Context) ([]*models.Upload, error) {
	authorExpr, thumbExpr, err := s.uploadImportColumns(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, original_filename, content_type, size_bytes, duration_seconds, COALESCE(description,''), `+authorExpr+`, `+thumbExpr+`, COALESCE(source_url,''), processing_status, created_at
		 FROM uploads ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.Upload
	for rows.Next() {
		u := &models.Upload{}
		if err := rows.Scan(&u.ID, &u.OriginalFilename, &u.ContentType, &u.SizeBytes, &u.DurationSeconds, &u.Description, &u.Author, &u.ThumbnailURL, &u.SourceURL, &u.ProcessingStatus, &u.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ListEpisodesPaginated 分页查询单集（page 从 1 开始，每页 perPage 条）。
// 返回当前页数据与总数。
func (s *Store) ListEpisodesPaginated(ctx context.Context, podcastID string, page, perPage int) ([]*models.Episode, int, error) {
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = 10
	}
	var total int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM episodes WHERE podcast_id = ?`, podcastID).Scan(&total); err != nil {
		return nil, 0, err
	}
	offset := (page - 1) * perPage
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, podcast_id, guid, title, COALESCE(description,''), audio_url, duration_seconds, published_at, COALESCE(chapters_json,'[]'), COALESCE(chapters_url,''), processing_status, created_at
		 FROM episodes WHERE podcast_id = ? ORDER BY published_at IS NULL, published_at DESC LIMIT ? OFFSET ?`,
		podcastID, perPage, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []*models.Episode
	for rows.Next() {
		e := &models.Episode{}
		var chaptersJSON string
		if err := rows.Scan(&e.ID, &e.PodcastID, &e.GUID, &e.Title, &e.Description, &e.AudioURL, &e.DurationSeconds, &e.PublishedAt, &chaptersJSON, &e.ChaptersURL, &e.ProcessingStatus, &e.CreatedAt); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal([]byte(chaptersJSON), &e.Chapters)
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// SetPodcastProcessingDepth 设置订阅处理深度（B05，ADR-0024 §2）。
// 只影响之后入队的新意图；深度不是布尔开关，非法值显式拒绝。
// 不因启用 knowledge_dj 批量重跑旧集：历史补处理需 Owner 单独发起意图。
func (s *Store) SetPodcastProcessingDepth(ctx context.Context, id string, depth models.ProcessingDepth) error {
	switch depth {
	case models.DepthKnowledge, models.DepthKnowledgeDJ:
	default:
		return fmt.Errorf("%w: 非法处理深度 %q", ErrInvalidEditorialState, depth)
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE podcasts SET processing_depth=? WHERE id=?`, string(depth), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
