package db

const schemaSQL = `
CREATE TABLE IF NOT EXISTS channels (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    source      TEXT NOT NULL,
    channel_id  TEXT NOT NULL,
    name        TEXT NOT NULL,
    url         TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    created_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(source, channel_id)
);

CREATE TABLE IF NOT EXISTS videos (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    source           TEXT NOT NULL,
    source_id        TEXT NOT NULL,
    channel_db_id    INTEGER REFERENCES channels(id) ON DELETE SET NULL,
    uploader_name    TEXT NOT NULL DEFAULT '',
    title            TEXT NOT NULL,
    description      TEXT NOT NULL DEFAULT '',
    upload_date      TEXT NOT NULL DEFAULT '',
    duration_sec     INTEGER NOT NULL DEFAULT 0,
    width            INTEGER NOT NULL DEFAULT 0,
    height           INTEGER NOT NULL DEFAULT 0,
    video_codec      TEXT NOT NULL DEFAULT '',
    audio_codec      TEXT NOT NULL DEFAULT '',
    filesize_bytes   INTEGER NOT NULL DEFAULT 0,
    dir_path         TEXT NOT NULL,
    video_file       TEXT NOT NULL DEFAULT 'video.mp4',
    thumbnail_file   TEXT NOT NULL DEFAULT '',
    info_file        TEXT NOT NULL DEFAULT 'info.json',
    original_url     TEXT NOT NULL DEFAULT '',
    language         TEXT NOT NULL DEFAULT '',
    archived_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    integrity_status TEXT NOT NULL DEFAULT 'ok',
    last_verified_at DATETIME,
    watch_position_sec REAL NOT NULL DEFAULT 0,
    watched          INTEGER NOT NULL DEFAULT 0,
    last_watched_at  DATETIME,
    UNIQUE(source, source_id)
);

CREATE INDEX IF NOT EXISTS idx_videos_channel ON videos(channel_db_id);
CREATE INDEX IF NOT EXISTS idx_videos_upload_date ON videos(upload_date DESC);
CREATE INDEX IF NOT EXISTS idx_videos_archived_at ON videos(archived_at DESC);

CREATE TABLE IF NOT EXISTS chapters (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    video_id  INTEGER NOT NULL REFERENCES videos(id) ON DELETE CASCADE,
    idx       INTEGER NOT NULL,
    title     TEXT NOT NULL,
    start_sec REAL NOT NULL,
    end_sec   REAL NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_chapters_video ON chapters(video_id, idx);

CREATE TABLE IF NOT EXISTS subtitles (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    video_id  INTEGER NOT NULL REFERENCES videos(id) ON DELETE CASCADE,
    lang      TEXT NOT NULL,
    label     TEXT NOT NULL DEFAULT '',
    is_auto   INTEGER NOT NULL DEFAULT 0,
    format    TEXT NOT NULL DEFAULT 'vtt',
    file_path TEXT NOT NULL,
    UNIQUE(video_id, lang)
);

CREATE TABLE IF NOT EXISTS subtitle_cues (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    video_id  INTEGER NOT NULL REFERENCES videos(id) ON DELETE CASCADE,
    lang      TEXT NOT NULL,
    start_sec REAL NOT NULL,
    end_sec   REAL NOT NULL,
    text      TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_cues_video_lang ON subtitle_cues(video_id, lang, start_sec);

CREATE VIRTUAL TABLE IF NOT EXISTS videos_fts USING fts5(
    title,
    description,
    uploader_name,
    content='videos',
    content_rowid='id',
    tokenize='unicode61 remove_diacritics 2'
);

CREATE TRIGGER IF NOT EXISTS videos_ai AFTER INSERT ON videos BEGIN
    INSERT INTO videos_fts(rowid, title, description, uploader_name)
    VALUES (new.id, new.title, new.description, new.uploader_name);
END;

CREATE TRIGGER IF NOT EXISTS videos_ad AFTER DELETE ON videos BEGIN
    INSERT INTO videos_fts(videos_fts, rowid, title, description, uploader_name)
    VALUES('delete', old.id, old.title, old.description, old.uploader_name);
END;

CREATE TRIGGER IF NOT EXISTS videos_au AFTER UPDATE ON videos BEGIN
    INSERT INTO videos_fts(videos_fts, rowid, title, description, uploader_name)
    VALUES('delete', old.id, old.title, old.description, old.uploader_name);
    INSERT INTO videos_fts(rowid, title, description, uploader_name)
    VALUES (new.id, new.title, new.description, new.uploader_name);
END;

CREATE VIRTUAL TABLE IF NOT EXISTS cues_fts USING fts5(
    text,
    content='subtitle_cues',
    content_rowid='id',
    tokenize='unicode61 remove_diacritics 2'
);

CREATE TRIGGER IF NOT EXISTS cues_ai AFTER INSERT ON subtitle_cues BEGIN
    INSERT INTO cues_fts(rowid, text) VALUES (new.id, new.text);
END;

CREATE TRIGGER IF NOT EXISTS cues_ad AFTER DELETE ON subtitle_cues BEGIN
    INSERT INTO cues_fts(cues_fts, rowid, text) VALUES('delete', old.id, old.text);
END;

CREATE TRIGGER IF NOT EXISTS cues_au AFTER UPDATE ON subtitle_cues BEGIN
    INSERT INTO cues_fts(cues_fts, rowid, text) VALUES('delete', old.id, old.text);
    INSERT INTO cues_fts(rowid, text) VALUES (new.id, new.text);
END;

CREATE TABLE IF NOT EXISTS file_checksums (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    video_id    INTEGER NOT NULL REFERENCES videos(id) ON DELETE CASCADE,
    rel_path    TEXT NOT NULL,
    sha256      TEXT NOT NULL,
    size_bytes  INTEGER NOT NULL DEFAULT 0,
    verified_at DATETIME,
    status      TEXT NOT NULL DEFAULT 'ok',
    UNIQUE(video_id, rel_path)
);

CREATE TABLE IF NOT EXISTS download_jobs (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    url             TEXT NOT NULL,
    source          TEXT NOT NULL DEFAULT 'youtube',
    job_type        TEXT NOT NULL DEFAULT 'auto',
    title           TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'queued',
    progress_pct    REAL NOT NULL DEFAULT 0,
    speed           TEXT NOT NULL DEFAULT '',
    eta             TEXT NOT NULL DEFAULT '',
    current_item    TEXT NOT NULL DEFAULT '',
    total_items     INTEGER NOT NULL DEFAULT 1,
    completed_items INTEGER NOT NULL DEFAULT 0,
    options_json    TEXT NOT NULL DEFAULT '{}',
    error_msg       TEXT NOT NULL DEFAULT '',
    created_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_jobs_status ON download_jobs(status, created_at);
`
