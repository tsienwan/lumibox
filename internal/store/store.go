// Package store 管理 SQLite 连接和数据库结构。
// 结构只通过 migrations 末尾追加的条目演进，已有条目永远不改。
package store

import (
	"database/sql"
	"fmt"

	_ "modernc.org/sqlite"
)

// migrations 按顺序执行，每条执行一次。只能在末尾追加。
// 编号会交到外面去的表（接口、签名地址、别的表里记着）一律写 AUTOINCREMENT：删掉的编号不能再发给新的一行。
// 重建这些表时，sqlite_sequence 里记着用到了几号的那一行也要带到新表。
var migrations = []string{
	// 1：用户、会话、凭据、设置、存储
	`CREATE TABLE users (
		id         INTEGER PRIMARY KEY,
		name       TEXT NOT NULL UNIQUE COLLATE NOCASE,
		pwd_hash   TEXT NOT NULL,
		role       TEXT NOT NULL,          -- admin / user
		root       TEXT NOT NULL DEFAULT '/',
		disabled   INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE sessions (
		id_hash    TEXT PRIMARY KEY,       -- 会话令牌的 SHA-256，令牌本身不落盘
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		created_at INTEGER NOT NULL,
		seen_at    INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		ip         TEXT NOT NULL DEFAULT '',
		ua         TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX sessions_user ON sessions(user_id);
	CREATE TABLE secrets (
		name       TEXT PRIMARY KEY,
		nonce      BLOB NOT NULL,
		sealed     BLOB NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE settings (
		key        TEXT PRIMARY KEY,
		version    INTEGER NOT NULL,
		value      TEXT NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE storages (
		id             INTEGER PRIMARY KEY,
		mount_path     TEXT NOT NULL UNIQUE,
		driver         TEXT NOT NULL,
		schema_version INTEGER NOT NULL DEFAULT 1,
		config         TEXT NOT NULL,      -- 普通配置（JSON）；凭据字段只存 ref:<名称>
		remark         TEXT NOT NULL DEFAULT '',
		sort_order     INTEGER NOT NULL DEFAULT 0,
		cache_ttl      INTEGER NOT NULL DEFAULT 60, -- 目录缓存秒数，0 表示不缓存
		disabled       INTEGER NOT NULL DEFAULT 0,
		created_at     INTEGER NOT NULL,
		updated_at     INTEGER NOT NULL
	);`,

	// 2：组、授权规则、元信息、分享、两步验证、Passkey、单点登录、应用密码、任务、播放进度、搜索
	`CREATE TABLE groups (
		id         INTEGER PRIMARY KEY,
		name       TEXT NOT NULL UNIQUE COLLATE NOCASE,
		created_at INTEGER NOT NULL
	);
	CREATE TABLE user_groups (
		user_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		group_id INTEGER NOT NULL REFERENCES groups(id) ON DELETE CASCADE,
		PRIMARY KEY (user_id, group_id)
	);
	CREATE TABLE rules (
		id           INTEGER PRIMARY KEY,
		subject_kind TEXT NOT NULL,              -- user / group / guest / everyone
		subject_id   INTEGER NOT NULL DEFAULT 0,
		path         TEXT NOT NULL,
		actions      TEXT NOT NULL,              -- 逗号分隔
		effect       TEXT NOT NULL,              -- allow / deny
		created_at   INTEGER NOT NULL
	);
	CREATE INDEX rules_subject ON rules(subject_kind, subject_id);
	CREATE TABLE metas (
		path       TEXT PRIMARY KEY,
		version    INTEGER NOT NULL,
		data       TEXT NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE shares (
		id             TEXT PRIMARY KEY,
		creator_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		pwd_hash       TEXT NOT NULL DEFAULT '',
		expires_at     INTEGER NOT NULL DEFAULT 0,
		max_access     INTEGER NOT NULL DEFAULT 0,
		accessed       INTEGER NOT NULL DEFAULT 0,
		allow_download INTEGER NOT NULL DEFAULT 1,
		allow_preview  INTEGER NOT NULL DEFAULT 1,
		proxy          INTEGER NOT NULL DEFAULT 1,
		remark         TEXT NOT NULL DEFAULT '',
		disabled       INTEGER NOT NULL DEFAULT 0,
		created_at     INTEGER NOT NULL
	);
	CREATE TABLE share_paths (
		share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
		idx      INTEGER NOT NULL,
		path     TEXT NOT NULL,
		PRIMARY KEY (share_id, idx)
	);
	CREATE TABLE share_visits (
		share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
		ip       TEXT NOT NULL,
		at       INTEGER NOT NULL,
		PRIMARY KEY (share_id, ip)
	);
	CREATE TABLE totp (
		user_id    INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
		last_step  INTEGER NOT NULL DEFAULT 0,
		enabled_at INTEGER NOT NULL
	);
	CREATE TABLE recovery_codes (
		user_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		code_hash TEXT NOT NULL,
		used_at   INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (user_id, code_hash)
	);
	CREATE TABLE passkeys (
		id         BLOB PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		name       TEXT NOT NULL,
		credential TEXT NOT NULL,                -- webauthn.Credential（JSON，带版本号见 version 列）
		version    INTEGER NOT NULL,
		created_at INTEGER NOT NULL,
		last_used  INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE oidc_links (
		provider   TEXT NOT NULL,
		subject    TEXT NOT NULL,
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		created_at INTEGER NOT NULL,
		PRIMARY KEY (provider, subject)
	);
	CREATE TABLE app_passwords (
		id         INTEGER PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		name       TEXT NOT NULL,
		prefix     TEXT NOT NULL UNIQUE,         -- 明文的前 8 个字符，用来定位
		hash       TEXT NOT NULL,
		read_only  INTEGER NOT NULL DEFAULT 0,
		path       TEXT NOT NULL DEFAULT '/',
		created_at INTEGER NOT NULL,
		last_used  INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE tasks (
		id           INTEGER PRIMARY KEY,
		kind         TEXT NOT NULL,
		state        TEXT NOT NULL,
		creator_id   INTEGER NOT NULL,
		title        TEXT NOT NULL,
		params       TEXT NOT NULL,              -- JSON，带 v 字段
		checkpoint   TEXT NOT NULL DEFAULT '',
		done_items   INTEGER NOT NULL DEFAULT 0,
		total_items  INTEGER NOT NULL DEFAULT 0,
		done_bytes   INTEGER NOT NULL DEFAULT 0,
		total_bytes  INTEGER NOT NULL DEFAULT 0,
		error        TEXT NOT NULL DEFAULT '',
		retries      INTEGER NOT NULL DEFAULT 0,
		created_at   INTEGER NOT NULL,
		started_at   INTEGER NOT NULL DEFAULT 0,
		finished_at  INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX tasks_state ON tasks(state);
	CREATE TABLE task_failures (
		task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		path    TEXT NOT NULL,
		error   TEXT NOT NULL
	);
	CREATE TABLE play_progress (
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		path       TEXT NOT NULL,
		seconds    REAL NOT NULL,
		updated_at INTEGER NOT NULL,
		PRIMARY KEY (user_id, path)
	);
	CREATE TABLE search_nodes (
		id         INTEGER PRIMARY KEY,
		path       TEXT NOT NULL UNIQUE,
		parent     TEXT NOT NULL,
		name       TEXT NOT NULL,
		is_dir     INTEGER NOT NULL,
		size       INTEGER NOT NULL,
		mtime      INTEGER NOT NULL,
		indexed_at INTEGER NOT NULL
	);
	CREATE INDEX search_parent ON search_nodes(parent);
	CREATE VIRTUAL TABLE search_fts USING fts5(name, content='search_nodes', content_rowid='id', tokenize='trigram');
	CREATE TRIGGER search_ai AFTER INSERT ON search_nodes BEGIN
		INSERT INTO search_fts(rowid, name) VALUES (new.id, new.name);
	END;
	CREATE TRIGGER search_ad AFTER DELETE ON search_nodes BEGIN
		INSERT INTO search_fts(search_fts, rowid, name) VALUES ('delete', old.id, old.name);
	END;
	CREATE TRIGGER search_au AFTER UPDATE ON search_nodes BEGIN
		INSERT INTO search_fts(search_fts, rowid, name) VALUES ('delete', old.id, old.name);
		INSERT INTO search_fts(rowid, name) VALUES (new.id, new.name);
	END;`,

	// 3：MCP 令牌（给 AI 客户端用，和 WebDAV 的应用密码分开管理）
	`CREATE TABLE mcp_tokens (
		id             INTEGER PRIMARY KEY,
		user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		name           TEXT NOT NULL,
		prefix         TEXT NOT NULL UNIQUE,
		hash           TEXT NOT NULL,
		read_only      INTEGER NOT NULL DEFAULT 0,
		path           TEXT NOT NULL DEFAULT '/',
		allow_settings INTEGER NOT NULL DEFAULT 0,  -- 允许调用设置类工具（仍然只对管理员生效）
		expires_at     INTEGER NOT NULL DEFAULT 0,
		created_at     INTEGER NOT NULL,
		last_used      INTEGER NOT NULL DEFAULT 0
	);`,

	// 4：存储可访问的组（没有记录表示不按组限制），用户头像
	`CREATE TABLE storage_groups (
		storage_id INTEGER NOT NULL REFERENCES storages(id) ON DELETE CASCADE,
		group_id   INTEGER NOT NULL REFERENCES groups(id) ON DELETE CASCADE,
		PRIMARY KEY (storage_id, group_id)
	);
	CREATE TABLE user_avatars (
		user_id    INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
		data       BLOB NOT NULL,     -- 服务器重新编码过的 PNG
		updated_at INTEGER NOT NULL
	);`,

	// 5：存储的自定义图标（空表示按存储类型显示）
	`ALTER TABLE storages ADD COLUMN icon TEXT NOT NULL DEFAULT '';`,

	// 6：站点标志（服务器重新编码过的 PNG；没有记录表示用默认标志）
	`CREATE TABLE site_logo (
		id         INTEGER PRIMARY KEY CHECK (id = 1),
		data       BLOB NOT NULL,
		updated_at INTEGER NOT NULL
	);`,

	// 7：存储的额度设置（JSON，见 vfs.Quota；空表示没设）
	`ALTER TABLE storages ADD COLUMN quota TEXT NOT NULL DEFAULT '';`,

	// 8：存储的出口代理（例如 socks5://192.0.2.10:1080；空表示直接连）
	`ALTER TABLE storages ADD COLUMN proxy TEXT NOT NULL DEFAULT '';`,

	// 9：出口代理的用户名（密码在凭据库里，名称是 storage/<编号>/proxy/password；空表示代理不用认证）
	`ALTER TABLE storages ADD COLUMN proxy_user TEXT NOT NULL DEFAULT '';`,

	// 10：会话的固定编号（登录设备列表、单独退出、加密库解锁状态用）、是否“保持登录”、令牌轮换和最近一次验证身份的时间。
	// 有效期改成按管理员的设置现算，expires_at 不再使用。已有的会话算“保持登录”，要做敏感操作时先再验证一次。
	`ALTER TABLE sessions ADD COLUMN sid TEXT NOT NULL DEFAULT '';
	UPDATE sessions SET sid = lower(hex(randomblob(12)));
	CREATE UNIQUE INDEX sessions_sid ON sessions(sid);
	ALTER TABLE sessions ADD COLUMN persistent INTEGER NOT NULL DEFAULT 1;
	ALTER TABLE sessions ADD COLUMN prev_hash TEXT NOT NULL DEFAULT '';
	ALTER TABLE sessions ADD COLUMN prev_until INTEGER NOT NULL DEFAULT 0;
	CREATE INDEX sessions_prev ON sessions(prev_hash);
	ALTER TABLE sessions ADD COLUMN rotated_at INTEGER NOT NULL DEFAULT 0;
	UPDATE sessions SET rotated_at = created_at;
	ALTER TABLE sessions ADD COLUMN verified_at INTEGER NOT NULL DEFAULT 0;`,

	// 11：应用密码和 API 令牌可以限定多个目录：paths 是 JSON 数组（全局路径，规范形式），取代原来的单个 path
	`ALTER TABLE app_passwords ADD COLUMN paths TEXT NOT NULL DEFAULT '["/"]';
	UPDATE app_passwords SET paths = json_array(path);
	ALTER TABLE app_passwords DROP COLUMN path;
	ALTER TABLE mcp_tokens ADD COLUMN paths TEXT NOT NULL DEFAULT '["/"]';
	UPDATE mcp_tokens SET paths = json_array(path);
	ALTER TABLE mcp_tokens DROP COLUMN path;`,

	// 12：搜索索引只在名字变了时重写全文索引（原来改大小、时间也会重写）；indexed_at 改成毫秒，用来分清同一秒里的先后
	`DROP TRIGGER search_au;
	UPDATE search_nodes SET indexed_at = indexed_at * 1000;
	CREATE TRIGGER search_au AFTER UPDATE OF name ON search_nodes BEGIN
		INSERT INTO search_fts(search_fts, rowid, name) VALUES ('delete', old.id, old.name);
		INSERT INTO search_fts(rowid, name) VALUES (new.id, new.name);
	END;`,

	// 13：回收站。storages.trash 是每个存储的开关（空表示按存储类型的默认）；trash 一行一项：
	// storage_id 和 path 是原来的位置（存储编号加存储内路径，挂载路径改了也对得上），
	// loc_id 和 token 是现在放在哪个存储的回收站的哪个子目录（经别名删除时和 storage_id 不同）；
	// lost 表示数据库里没有它的来历、在存储里找到后补上的，只给管理员看
	`ALTER TABLE storages ADD COLUMN trash TEXT NOT NULL DEFAULT '';
	CREATE TABLE trash (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		storage_id INTEGER NOT NULL,
		path       TEXT    NOT NULL,
		loc_id     INTEGER NOT NULL,
		token      TEXT    NOT NULL UNIQUE,
		name       TEXT    NOT NULL,
		is_dir     INTEGER NOT NULL DEFAULT 0,
		size       INTEGER NOT NULL DEFAULT 0,
		mtime      INTEGER NOT NULL DEFAULT 0,
		user_id    INTEGER NOT NULL DEFAULT 0,
		deleted_at INTEGER NOT NULL,
		lost       INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX trash_deleted ON trash(deleted_at);`,

	// 14：操作记录。user_name 是当时的用户名（用户删了也看得出是谁），client 是 API 令牌或应用密码的名字；
	// target 是涉及的路径或名字，一行一个，最多 50 个，n 是实际的个数
	`CREATE TABLE events (
		id        INTEGER PRIMARY KEY AUTOINCREMENT,
		at        INTEGER NOT NULL,
		user_id   INTEGER NOT NULL DEFAULT 0,
		user_name TEXT    NOT NULL DEFAULT '',
		via       TEXT    NOT NULL,
		client    TEXT    NOT NULL DEFAULT '',
		ip        TEXT    NOT NULL DEFAULT '',
		action    TEXT    NOT NULL,
		target    TEXT    NOT NULL DEFAULT '',
		n         INTEGER NOT NULL DEFAULT 1,
		detail    TEXT    NOT NULL DEFAULT ''
	);
	CREATE INDEX events_at ON events(at);`,

	// 15：定时任务。sync_files 记单向同步上次复制时源文件的样子，用来判断有没有变。
	`CREATE TABLE schedules (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		kind        TEXT    NOT NULL,
		spec        TEXT    NOT NULL,
		params      TEXT    NOT NULL DEFAULT '{}',
		enabled     INTEGER NOT NULL DEFAULT 1,
		created_by  INTEGER NOT NULL,
		created_at  INTEGER NOT NULL,
		updated_at  INTEGER NOT NULL,
		last_at     INTEGER NOT NULL DEFAULT 0,
		last_task   INTEGER NOT NULL DEFAULT 0,
		last_state  TEXT    NOT NULL DEFAULT '',
		last_end    INTEGER NOT NULL DEFAULT 0,
		last_error  TEXT    NOT NULL DEFAULT '',
		last_result TEXT    NOT NULL DEFAULT '',
		skipped_at  INTEGER NOT NULL DEFAULT 0,
		state       TEXT    NOT NULL DEFAULT ''
	);
	CREATE TABLE sync_files (
		schedule_id INTEGER NOT NULL REFERENCES schedules(id) ON DELETE CASCADE,
		path        TEXT    NOT NULL,
		size        INTEGER NOT NULL,
		mtime       INTEGER NOT NULL,
		PRIMARY KEY (schedule_id, path)
	) WITHOUT ROWID;`,

	// 16：收文件链接：没有账号的人往指定目录里上传。files 和 bytes 是一共收了多少。
	`CREATE TABLE receive_links (
		id         TEXT PRIMARY KEY,
		creator_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		path       TEXT    NOT NULL,
		title      TEXT    NOT NULL DEFAULT '',
		pwd_hash   TEXT    NOT NULL DEFAULT '',
		expires_at INTEGER NOT NULL DEFAULT 0,
		max_size   INTEGER NOT NULL DEFAULT 0,
		max_files  INTEGER NOT NULL DEFAULT 0,
		max_total  INTEGER NOT NULL DEFAULT 0,
		exts       TEXT    NOT NULL DEFAULT '',
		files      INTEGER NOT NULL DEFAULT 0,
		bytes      INTEGER NOT NULL DEFAULT 0,
		last_at    INTEGER NOT NULL DEFAULT 0,
		disabled   INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL
	);`,

	// 17：读到过的拍摄时间，照片视图用。key 是路径、大小、修改时间的摘要；只是缓存，丢了会重新读。
	`CREATE TABLE photo_times (
		key   BLOB    PRIMARY KEY,
		taken INTEGER NOT NULL,
		wall  INTEGER NOT NULL,
		seen  INTEGER NOT NULL
	) WITHOUT ROWID;`,

	// 18：被覆盖的旧版本：文件在存储的回收站目录里，见 internal/versions。
	`CREATE TABLE versions (
		id     INTEGER PRIMARY KEY,
		loc_id INTEGER NOT NULL,
		path   TEXT    NOT NULL,
		token  TEXT    NOT NULL UNIQUE,
		name   TEXT    NOT NULL,
		size   INTEGER NOT NULL,
		mtime  INTEGER NOT NULL,
		at     INTEGER NOT NULL,
		state  INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX idx_versions_path ON versions(loc_id, path, id);`,

	// 19：经过服务器的流量，按天累计，见 internal/traffic。
	`CREATE TABLE traffic (
		day       TEXT    NOT NULL,
		loc_id    INTEGER NOT NULL,
		user_id   INTEGER NOT NULL,
		source    TEXT    NOT NULL,
		bytes_in  INTEGER NOT NULL,
		bytes_out INTEGER NOT NULL,
		PRIMARY KEY (day, loc_id, user_id, source)
	) WITHOUT ROWID;`,

	// 20：收藏。path 是全局路径，shown 是上一次给本人看到的路径（没权限看了就只显示它）；
	// missing 表示上一次核对时已经不在了。播放进度也要按路径找（改名、移动时跟着改），补一个索引。
	`CREATE TABLE favorites (
		id         INTEGER PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		path       TEXT    NOT NULL,
		parent     TEXT    NOT NULL,
		is_dir     INTEGER NOT NULL,
		shown      TEXT    NOT NULL,
		pos        INTEGER NOT NULL,
		missing    INTEGER NOT NULL DEFAULT 0,
		checked_at INTEGER NOT NULL DEFAULT 0,
		UNIQUE (user_id, path)
	);
	CREATE INDEX favorites_path ON favorites(path);
	CREATE INDEX favorites_parent ON favorites(parent);
	CREATE INDEX play_progress_path ON play_progress(path);`,

	// 21：最近。recent 记打开过的和新增的（kind），每人只留最近的一些；users.recent_off 是本人关掉了。
	// play_progress 加上总长（好显示进度条），视频、音频记的是秒，分页的文档记的是页码；
	// parent 和 missing 与收藏同理。取上级目录：去掉末尾不是 / 的字符，再去掉 /。
	`CREATE TABLE recent (
		user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		kind    TEXT    NOT NULL,
		path    TEXT    NOT NULL,
		parent  TEXT    NOT NULL,
		is_dir  INTEGER NOT NULL,
		at      INTEGER NOT NULL,
		missing INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (user_id, kind, path)
	) WITHOUT ROWID;
	CREATE INDEX recent_at ON recent(user_id, kind, at);
	CREATE INDEX recent_path ON recent(path);
	CREATE INDEX recent_parent ON recent(parent);
	ALTER TABLE users ADD COLUMN recent_off INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE play_progress ADD COLUMN total REAL NOT NULL DEFAULT 0;
	ALTER TABLE play_progress ADD COLUMN parent TEXT NOT NULL DEFAULT '';
	ALTER TABLE play_progress ADD COLUMN missing INTEGER NOT NULL DEFAULT 0;
	DELETE FROM play_progress WHERE seconds <= 0;
	UPDATE play_progress SET parent = rtrim(rtrim(path, replace(path, '/', '')), '/');
	UPDATE play_progress SET parent = '/' WHERE parent = '';
	CREATE INDEX play_progress_parent ON play_progress(parent);`,

	// 22：分享的访问记录（每个分享只留最近的一些）和每天的合计，都按操作记录的保留期清理
	`CREATE TABLE share_log (
		id       INTEGER PRIMARY KEY,
		share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
		at       INTEGER NOT NULL,
		ip       TEXT NOT NULL,
		origin   TEXT NOT NULL,
		action   TEXT NOT NULL,
		path     TEXT NOT NULL
	);
	CREATE INDEX share_log_share ON share_log(share_id, id);
	CREATE INDEX share_log_at ON share_log(at);
	CREATE TABLE share_days (
		share_id  TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
		day       TEXT NOT NULL,
		visits    INTEGER NOT NULL DEFAULT 0,
		downloads INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (share_id, day)
	) WITHOUT ROWID;`,

	// 23：应用密码和 API 令牌的编号不再重用（AUTOINCREMENT 只能重建表加上）：修改和吊销都按编号认，
	// 删掉编号最大的再新建一个，别处还开着的旧窗口就会改到、删到新的那个。
	// 用户已经不在了的不搬（有人用别的工具删过用户时会留下，本来就用不了）：搬过去违反外键，升级失败，程序就启动不了
	`CREATE TABLE app_passwords_new (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		name       TEXT NOT NULL,
		prefix     TEXT NOT NULL UNIQUE,         -- 明文的前 8 个字符，用来定位
		hash       TEXT NOT NULL,
		read_only  INTEGER NOT NULL DEFAULT 0,
		paths      TEXT NOT NULL DEFAULT '["/"]', -- JSON 数组（全局路径，规范形式）
		created_at INTEGER NOT NULL,
		last_used  INTEGER NOT NULL DEFAULT 0
	);
	INSERT INTO app_passwords_new(id, user_id, name, prefix, hash, read_only, paths, created_at, last_used)
		SELECT id, user_id, name, prefix, hash, read_only, paths, created_at, last_used FROM app_passwords
		WHERE user_id IN (SELECT id FROM users);
	DROP TABLE app_passwords;
	ALTER TABLE app_passwords_new RENAME TO app_passwords;
	CREATE TABLE mcp_tokens_new (
		id             INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		name           TEXT NOT NULL,
		prefix         TEXT NOT NULL UNIQUE,
		hash           TEXT NOT NULL,
		read_only      INTEGER NOT NULL DEFAULT 0,
		paths          TEXT NOT NULL DEFAULT '["/"]',
		allow_settings INTEGER NOT NULL DEFAULT 0,  -- 允许调用设置类工具（仍然只对管理员生效）
		expires_at     INTEGER NOT NULL DEFAULT 0,
		created_at     INTEGER NOT NULL,
		last_used      INTEGER NOT NULL DEFAULT 0
	);
	INSERT INTO mcp_tokens_new(id, user_id, name, prefix, hash, read_only, paths, allow_settings, expires_at, created_at, last_used)
		SELECT id, user_id, name, prefix, hash, read_only, paths, allow_settings, expires_at, created_at, last_used FROM mcp_tokens
		WHERE user_id IN (SELECT id FROM users);
	DROP TABLE mcp_tokens;
	ALTER TABLE mcp_tokens_new RENAME TO mcp_tokens;`,

	// 24：其余会交到外面去的编号也不再重用。最重的是用户：没到期的签名地址里写着用户编号，删了人再新建一个，
	// 拿到同一个编号，旧地址就按新用户的权限又能用了；旧的操作记录、流量、任务也会算到新用户名下。
	//
	// 不像上一条那样重建表：users 被十几张表用外键引用，迁移在事务里关不掉外键，DROP TABLE 会连带删光会话、分享、收藏。
	// AUTOINCREMENT 不影响数据怎么存，只改表的定义就行（SQLite 文档里给“不影响存储内容的改动”的办法），一行数据都不碰；
	// RESET 让后面的语句按新定义重新解析，定义改坏了会在这个事务里报错、整个退回。
	//
	// 从现有的（升级后还没新建过就先删掉了，也要记得）和别处还记着的（升级之前就删掉了）最大编号往后发。
	// 记着的编号有的是接口原样存下的（规则的主体、单点登录的默认组），大得离谱的不算。
	// 升级之前删掉、别处又没留下痕迹的（组、规则、存储多半如此），升级时还开着的旧窗口记得它：
	// 不知道用到过几号，所以再空出一千个（和 idGap 一样）。全新的库里还没有用户，从 1 开始。
	`PRAGMA writable_schema = ON;
	UPDATE sqlite_schema SET sql = replace(sql, 'INTEGER PRIMARY KEY,', 'INTEGER PRIMARY KEY AUTOINCREMENT,')
		WHERE type = 'table' AND name IN ('users', 'groups', 'rules', 'storages', 'tasks', 'favorites', 'versions');
	PRAGMA writable_schema = RESET;
	CREATE TABLE used_ids (name TEXT, id INTEGER);
	INSERT INTO used_ids(name, id)
		SELECT column1, 0 FROM (VALUES ('users'), ('groups'), ('rules'), ('storages'), ('tasks'), ('favorites'), ('versions'))
			WHERE EXISTS (SELECT 1 FROM users)
		UNION SELECT 'users', id FROM users
		UNION SELECT 'users', user_id FROM sessions
		UNION SELECT 'users', user_id FROM user_groups
		UNION SELECT 'users', user_id FROM user_avatars
		UNION SELECT 'users', user_id FROM totp
		UNION SELECT 'users', user_id FROM recovery_codes
		UNION SELECT 'users', user_id FROM passkeys
		UNION SELECT 'users', user_id FROM oidc_links
		UNION SELECT 'users', user_id FROM app_passwords
		UNION SELECT 'users', user_id FROM mcp_tokens
		UNION SELECT 'users', user_id FROM play_progress
		UNION SELECT 'users', user_id FROM favorites
		UNION SELECT 'users', user_id FROM recent
		UNION SELECT 'users', user_id FROM trash
		UNION SELECT 'users', user_id FROM events
		UNION SELECT 'users', user_id FROM traffic
		UNION SELECT 'users', creator_id FROM shares
		UNION SELECT 'users', creator_id FROM receive_links
		UNION SELECT 'users', creator_id FROM tasks
		UNION SELECT 'users', created_by FROM schedules
		UNION SELECT 'users', subject_id FROM rules WHERE subject_kind = 'user'
		UNION SELECT 'users', CAST(substr(name, 11) AS INTEGER) FROM secrets WHERE name GLOB 'auth/totp/*'
		UNION SELECT 'groups', id FROM groups
		UNION SELECT 'groups', group_id FROM user_groups
		UNION SELECT 'groups', group_id FROM storage_groups
		UNION SELECT 'groups', subject_id FROM rules WHERE subject_kind = 'group'
		UNION SELECT 'groups', t.atom FROM settings s, json_tree(CASE WHEN json_valid(s.value) THEN s.value ELSE '{}' END) t
			WHERE s.key = 'oidc' AND t.key = 'default_group'
		UNION SELECT 'storages', id FROM storages
		UNION SELECT 'storages', storage_id FROM storage_groups
		UNION SELECT 'storages', storage_id FROM trash
		UNION SELECT 'storages', loc_id FROM trash
		UNION SELECT 'storages', loc_id FROM versions
		UNION SELECT 'storages', loc_id FROM traffic
		UNION SELECT 'storages', CAST(substr(name, 9) AS INTEGER) FROM secrets WHERE name GLOB 'storage/*'
		UNION SELECT 'rules', id FROM rules
		UNION SELECT 'favorites', id FROM favorites
		UNION SELECT 'versions', id FROM versions
		UNION SELECT 'tasks', id FROM tasks
		UNION SELECT 'tasks', task_id FROM task_failures
		UNION SELECT 'tasks', last_task FROM schedules
		UNION SELECT 'tasks', CAST(substr(target, 2) AS INTEGER) FROM events WHERE action GLOB 'task.*' AND target GLOB '#*';
	INSERT INTO sqlite_sequence(name, seq)
		SELECT name, MAX(id) + 1000 FROM used_ids WHERE id BETWEEN 0 AND 1000000000 GROUP BY name;
	DROP TABLE used_ids;`,

	// 25：离线下载存进网盘之前定好的放置计划（哪个文件存成什么）。有文件没存进去时，照它只补没存成的，不用重新下载。
	`ALTER TABLE tasks ADD COLUMN layout TEXT NOT NULL DEFAULT '';`,

	// 26：离线下载结束以后，没存进网盘的文件还在临时目录里占着多少字节。
	`ALTER TABLE tasks ADD COLUMN kept INTEGER NOT NULL DEFAULT 0;`,

	// 27：同一账号的一次下载请求只建一个任务。清理任务后断开关联，留下用过的编号，不能再凭它新建。
	`CREATE TABLE task_receipts (
		creator_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		key_hash   BLOB NOT NULL,
		task_id    INTEGER REFERENCES tasks(id) ON DELETE SET NULL,
		created_at INTEGER NOT NULL,
		PRIMARY KEY (creator_id, key_hash)
	) WITHOUT ROWID;
	CREATE INDEX task_receipts_task ON task_receipts(task_id) WHERE task_id IS NOT NULL;`,
}

// Open 打开（必要时创建）数据库并执行未执行过的迁移；要改结构时先留一份快照（见 snapshot.go）。
func Open(path string) (*sql.DB, error) {
	db, done, err := open(path)
	if err != nil {
		return nil, err
	}
	if done > len(migrations) {
		db.Close()
		if err := recoverSnapshot(path, done); err != nil {
			return nil, err
		}
		if db, done, err = open(path); err != nil {
			return nil, err
		}
	}
	if err := migrate(db, path, done); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// OpenRead 给已经用 Open 打开的数据库另开只读的连接，给查得久的读取用（现在只有搜索）：
// Open 的那一个连接被占着时，登录校验、列目录都要排队。数据库是 WAL 模式，读的时候不挡写。
// 要在 Open 返回的连接之前关掉；还原、换新版本会替换数据库文件，那之前也要关。
func OpenRead(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", dsn(path)+"&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func dsn(path string) string {
	return "file:" + path + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
}

// open 打开数据库，返回它的结构版本（新建的是 0）。
func open(path string) (*sql.DB, int, error) {
	// 事务一开始就取写锁：先读后写的事务，中间别的写者（比如命令行重设密码）写过库就会直接失败，等也没用。
	db, err := sql.Open("sqlite", dsn(path)+"&_txlock=immediate")
	if err != nil {
		return nil, 0, err
	}
	// SQLite 只允许一个写者；一个连接最简单，也避免“database is locked”。
	db.SetMaxOpenConns(1)
	var done int
	if _, err = db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY)`); err == nil {
		err = db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&done)
	}
	if err != nil {
		db.Close()
		return nil, 0, err
	}
	return db, done, nil
}

func migrate(db *sql.DB, path string, done int) error {
	if done > 0 && done < len(migrations) {
		if err := takeSnapshot(db, path, done, len(migrations)); err != nil {
			return fmt.Errorf("升级前给数据库留快照失败（磁盘空间不够？），没有改动数据库：%w", err)
		}
	}
	for i := done; i < len(migrations); i++ {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("执行第 %d 条数据库迁移失败：%w", i+1, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations(version) VALUES (?)`, i+1); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}
