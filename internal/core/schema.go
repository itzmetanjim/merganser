package core

// schema holds the steps that bring a database up to date. Steps that have
// been released never change; new ones go at the end.
var schema = []string{`
CREATE TABLE users (
  id {id}, login TEXT NOT NULL, lower_login TEXT NOT NULL UNIQUE, kind TEXT NOT NULL,
  name TEXT, email TEXT, bio TEXT, company TEXT, location TEXT, website TEXT, pronouns TEXT,
  avatar TEXT, password TEXT, admin BIGINT NOT NULL DEFAULT 0, status TEXT NOT NULL DEFAULT 'active',
  totp TEXT, recovery TEXT, email_public BIGINT NOT NULL DEFAULT 0,
  host TEXT NOT NULL DEFAULT '', actor_url TEXT NOT NULL DEFAULT '', actor_key TEXT, private_key TEXT,
  prefs TEXT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL, seen_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX users_actor ON users (actor_url);
CREATE TABLE emails (
  id {id}, user_id BIGINT NOT NULL, email TEXT NOT NULL, lower_email TEXT NOT NULL UNIQUE,
  verified BIGINT NOT NULL, main BIGINT NOT NULL, token TEXT
);
CREATE TABLE sessions (
  id {id}, hash TEXT NOT NULL UNIQUE, user_id BIGINT NOT NULL, csrf TEXT NOT NULL, agent TEXT, ip TEXT,
  sudo_at BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, seen_at BIGINT NOT NULL, expires_at BIGINT NOT NULL
);
CREATE TABLE tokens (
  id {id}, hash TEXT NOT NULL UNIQUE, last_eight TEXT NOT NULL, user_id BIGINT NOT NULL, kind TEXT NOT NULL, name TEXT NOT NULL,
  scopes TEXT, permissions TEXT, repos TEXT, app_id BIGINT NOT NULL DEFAULT 0, installation_id BIGINT NOT NULL DEFAULT 0,
  owner_id BIGINT NOT NULL DEFAULT 0, job_id BIGINT NOT NULL DEFAULT 0, refresh_hash TEXT,
  created_at BIGINT NOT NULL, used_at BIGINT NOT NULL DEFAULT 0, expires_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX tokens_user ON tokens (user_id);
CREATE TABLE ssh_keys (
  id {id}, user_id BIGINT NOT NULL DEFAULT 0, repo_id BIGINT NOT NULL DEFAULT 0, use TEXT NOT NULL, title TEXT NOT NULL,
  key_type TEXT NOT NULL, public_key TEXT NOT NULL, fingerprint TEXT NOT NULL, read_only BIGINT NOT NULL DEFAULT 0,
  added_by BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, used_at BIGINT NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX ssh_keys_fp ON ssh_keys (fingerprint, use, repo_id);
CREATE INDEX ssh_keys_user ON ssh_keys (user_id);
CREATE TABLE gpg_keys (
  id {id}, user_id BIGINT NOT NULL, name TEXT, key_id TEXT NOT NULL, subkeys TEXT, emails TEXT, armored TEXT NOT NULL,
  created_at BIGINT NOT NULL, expires_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX gpg_keys_key ON gpg_keys (key_id);
CREATE TABLE passkeys (
  id {id}, user_id BIGINT NOT NULL, name TEXT NOT NULL, credential_id TEXT NOT NULL UNIQUE, credential TEXT NOT NULL,
  created_at BIGINT NOT NULL, used_at BIGINT NOT NULL DEFAULT 0
);
CREATE TABLE identities (
  id {id}, user_id BIGINT NOT NULL, provider TEXT NOT NULL, subject TEXT NOT NULL, created_at BIGINT NOT NULL
);
CREATE UNIQUE INDEX identities_who ON identities (provider, subject);
CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL, expires_at BIGINT NOT NULL DEFAULT 0);
CREATE TABLE org_members (
  id {id}, org_id BIGINT NOT NULL, user_id BIGINT NOT NULL, role TEXT NOT NULL, state TEXT NOT NULL,
  public BIGINT NOT NULL DEFAULT 0, invited_by BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL
);
CREATE UNIQUE INDEX org_members_pair ON org_members (org_id, user_id);
CREATE INDEX org_members_user ON org_members (user_id);
CREATE TABLE teams (
  id {id}, org_id BIGINT NOT NULL, parent_id BIGINT NOT NULL DEFAULT 0, name TEXT NOT NULL, slug TEXT NOT NULL,
  description TEXT, privacy TEXT NOT NULL, permission TEXT NOT NULL, notify BIGINT NOT NULL DEFAULT 1,
  created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE UNIQUE INDEX teams_slug ON teams (org_id, slug);
CREATE TABLE team_members (team_id BIGINT NOT NULL, user_id BIGINT NOT NULL, role TEXT NOT NULL, PRIMARY KEY (team_id, user_id));
CREATE INDEX team_members_user ON team_members (user_id);
CREATE TABLE team_repos (team_id BIGINT NOT NULL, repo_id BIGINT NOT NULL, permission TEXT NOT NULL, PRIMARY KEY (team_id, repo_id));
CREATE INDEX team_repos_repo ON team_repos (repo_id);
CREATE TABLE repos (
  id {id}, owner_id BIGINT NOT NULL, name TEXT NOT NULL, lower_name TEXT NOT NULL, description TEXT, homepage TEXT,
  visibility TEXT NOT NULL, fork_of BIGINT NOT NULL DEFAULT 0, source_id BIGINT NOT NULL DEFAULT 0, template BIGINT NOT NULL DEFAULT 0,
  template_id BIGINT NOT NULL DEFAULT 0, archived BIGINT NOT NULL DEFAULT 0, disabled BIGINT NOT NULL DEFAULT 0,
  branch TEXT NOT NULL, format TEXT NOT NULL, dir TEXT NOT NULL, settings TEXT, topics TEXT, languages TEXT, language TEXT, license TEXT,
  properties TEXT, mirror TEXT, size BIGINT NOT NULL DEFAULT 0, stars BIGINT NOT NULL DEFAULT 0, forks BIGINT NOT NULL DEFAULT 0,
  watchers BIGINT NOT NULL DEFAULT 0, open_issues BIGINT NOT NULL DEFAULT 0, open_pulls BIGINT NOT NULL DEFAULT 0,
  next_number BIGINT NOT NULL DEFAULT 1, pushed_at BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE UNIQUE INDEX repos_name ON repos (owner_id, lower_name);
CREATE INDEX repos_fork ON repos (fork_of);
CREATE TABLE redirects (kind TEXT NOT NULL, name TEXT NOT NULL, target_id BIGINT NOT NULL, PRIMARY KEY (kind, name));
CREATE TABLE collaborators (repo_id BIGINT NOT NULL, user_id BIGINT NOT NULL, permission TEXT NOT NULL, PRIMARY KEY (repo_id, user_id));
CREATE INDEX collaborators_user ON collaborators (user_id);
CREATE TABLE repo_invites (
  id {id}, repo_id BIGINT NOT NULL, user_id BIGINT NOT NULL, inviter_id BIGINT NOT NULL, permission TEXT NOT NULL, created_at BIGINT NOT NULL
);
CREATE TABLE stars (user_id BIGINT NOT NULL, repo_id BIGINT NOT NULL, created_at BIGINT NOT NULL, PRIMARY KEY (user_id, repo_id));
CREATE INDEX stars_repo ON stars (repo_id);
CREATE TABLE watches (user_id BIGINT NOT NULL, repo_id BIGINT NOT NULL, mode TEXT NOT NULL, created_at BIGINT NOT NULL, PRIMARY KEY (user_id, repo_id));
CREATE INDEX watches_repo ON watches (repo_id);
CREATE TABLE follows (user_id BIGINT NOT NULL, target_id BIGINT NOT NULL, created_at BIGINT NOT NULL, PRIMARY KEY (user_id, target_id));
CREATE INDEX follows_target ON follows (target_id);
CREATE TABLE blocks (user_id BIGINT NOT NULL, target_id BIGINT NOT NULL, created_at BIGINT NOT NULL, PRIMARY KEY (user_id, target_id));
CREATE TABLE oid_map (repo_id BIGINT NOT NULL, old_id TEXT NOT NULL, new_id TEXT NOT NULL, PRIMARY KEY (repo_id, old_id));

CREATE TABLE labels (
  id {id}, repo_id BIGINT NOT NULL, name TEXT NOT NULL, lower_name TEXT NOT NULL, color TEXT NOT NULL, description TEXT, standard BIGINT NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX labels_name ON labels (repo_id, lower_name);
CREATE TABLE milestones (
  id {id}, repo_id BIGINT NOT NULL, number BIGINT NOT NULL, title TEXT NOT NULL, description TEXT, state TEXT NOT NULL, creator_id BIGINT NOT NULL,
  due_on BIGINT NOT NULL DEFAULT 0, open_issues BIGINT NOT NULL DEFAULT 0, closed_issues BIGINT NOT NULL DEFAULT 0,
  created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL, closed_at BIGINT NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX milestones_number ON milestones (repo_id, number);
CREATE TABLE issues (
  id {id}, repo_id BIGINT NOT NULL, number BIGINT NOT NULL, pull BIGINT NOT NULL DEFAULT 0, title TEXT NOT NULL, body TEXT,
  author_id BIGINT NOT NULL, state TEXT NOT NULL, reason TEXT, locked BIGINT NOT NULL DEFAULT 0, lock_reason TEXT,
  milestone_id BIGINT NOT NULL DEFAULT 0, type_id BIGINT NOT NULL DEFAULT 0, comments BIGINT NOT NULL DEFAULT 0,
  parent_id BIGINT NOT NULL DEFAULT 0, position BIGINT NOT NULL DEFAULT 0, pinned BIGINT NOT NULL DEFAULT 0, app_id BIGINT NOT NULL DEFAULT 0,
  closed_by BIGINT NOT NULL DEFAULT 0, remote_url TEXT NOT NULL DEFAULT '', edited_at BIGINT NOT NULL DEFAULT 0,
  created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL, closed_at BIGINT NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX issues_number ON issues (repo_id, number);
CREATE INDEX issues_list ON issues (repo_id, pull, state, created_at);
CREATE INDEX issues_author ON issues (author_id);
CREATE INDEX issues_parent ON issues (parent_id);
CREATE INDEX issues_milestone ON issues (milestone_id);
CREATE TABLE issue_labels (issue_id BIGINT NOT NULL, label_id BIGINT NOT NULL, PRIMARY KEY (issue_id, label_id));
CREATE INDEX issue_labels_label ON issue_labels (label_id);
CREATE TABLE issue_assignees (issue_id BIGINT NOT NULL, user_id BIGINT NOT NULL, PRIMARY KEY (issue_id, user_id));
CREATE INDEX issue_assignees_user ON issue_assignees (user_id);
CREATE TABLE issue_links (kind TEXT NOT NULL, from_id BIGINT NOT NULL, to_id BIGINT NOT NULL, created_at BIGINT NOT NULL, PRIMARY KEY (kind, from_id, to_id));
CREATE INDEX issue_links_to ON issue_links (to_id);
CREATE TABLE issue_types (
  id {id}, owner_id BIGINT NOT NULL, name TEXT NOT NULL, description TEXT, color TEXT, enabled BIGINT NOT NULL, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE TABLE issue_fields (
  id {id}, owner_id BIGINT NOT NULL, name TEXT NOT NULL, description TEXT, data_type TEXT NOT NULL, options TEXT, visibility TEXT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE TABLE issue_field_values (issue_id BIGINT NOT NULL, field_id BIGINT NOT NULL, value TEXT NOT NULL, PRIMARY KEY (issue_id, field_id));
CREATE TABLE comments (
  id {id}, kind TEXT NOT NULL, repo_id BIGINT NOT NULL, subject_id BIGINT NOT NULL, author_id BIGINT NOT NULL, body TEXT NOT NULL,
  review_id BIGINT NOT NULL DEFAULT 0, thread_id BIGINT NOT NULL DEFAULT 0, reply_to BIGINT NOT NULL DEFAULT 0,
  commit_id TEXT, original_commit_id TEXT, path TEXT, side TEXT, line BIGINT NOT NULL DEFAULT 0, start_line BIGINT NOT NULL DEFAULT 0, start_side TEXT,
  original_line BIGINT NOT NULL DEFAULT 0, original_start_line BIGINT NOT NULL DEFAULT 0, hunk TEXT, subject_type TEXT,
  pending BIGINT NOT NULL DEFAULT 0, hidden TEXT, pinned BIGINT NOT NULL DEFAULT 0, answer BIGINT NOT NULL DEFAULT 0, app_id BIGINT NOT NULL DEFAULT 0,
  remote_url TEXT NOT NULL DEFAULT '', edited_at BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE INDEX comments_subject ON comments (kind, subject_id, created_at);
CREATE INDEX comments_repo ON comments (repo_id, kind);
CREATE INDEX comments_review ON comments (review_id);
CREATE INDEX comments_thread ON comments (thread_id);
CREATE TABLE reactions (
  id {id}, kind TEXT NOT NULL, subject_id BIGINT NOT NULL, user_id BIGINT NOT NULL, content TEXT NOT NULL, created_at BIGINT NOT NULL
);
CREATE UNIQUE INDEX reactions_one ON reactions (kind, subject_id, user_id, content);
CREATE TABLE issue_events (
  id {id}, repo_id BIGINT NOT NULL, issue_id BIGINT NOT NULL, actor_id BIGINT NOT NULL, event TEXT NOT NULL, commit_id TEXT, data TEXT, created_at BIGINT NOT NULL
);
CREATE INDEX issue_events_issue ON issue_events (issue_id);
CREATE INDEX issue_events_repo ON issue_events (repo_id);
CREATE TABLE edits (
  id {id}, kind TEXT NOT NULL, subject_id BIGINT NOT NULL, editor_id BIGINT NOT NULL, before TEXT, created_at BIGINT NOT NULL
);
CREATE INDEX edits_subject ON edits (kind, subject_id);

CREATE TABLE pulls (
  id {id}, issue_id BIGINT NOT NULL UNIQUE, repo_id BIGINT NOT NULL, head_repo_id BIGINT NOT NULL, head_owner_id BIGINT NOT NULL DEFAULT 0,
  head_ref TEXT NOT NULL, head_id TEXT NOT NULL, base_ref TEXT NOT NULL, base_id TEXT NOT NULL, merge_base TEXT, head_url TEXT NOT NULL DEFAULT '',
  draft BIGINT NOT NULL DEFAULT 0, merged_at BIGINT NOT NULL DEFAULT 0, merged_by BIGINT NOT NULL DEFAULT 0, merge_id TEXT, merge_method TEXT,
  test_id TEXT, mergeable TEXT NOT NULL DEFAULT 'unknown', conflicts TEXT, maintainer_edit BIGINT NOT NULL DEFAULT 0, auto_merge TEXT,
  additions BIGINT NOT NULL DEFAULT 0, deletions BIGINT NOT NULL DEFAULT 0, files BIGINT NOT NULL DEFAULT 0, commits BIGINT NOT NULL DEFAULT 0,
  stack_id BIGINT NOT NULL DEFAULT 0, stack_pos BIGINT NOT NULL DEFAULT 0, queued_at BIGINT NOT NULL DEFAULT 0, head_deleted BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX pulls_head ON pulls (head_repo_id, head_ref);
CREATE INDEX pulls_base ON pulls (repo_id, base_ref);
CREATE TABLE pull_versions (
  id {id}, pull_id BIGINT NOT NULL, number BIGINT NOT NULL, head_id TEXT NOT NULL, base_id TEXT NOT NULL, forced BIGINT NOT NULL, pusher_id BIGINT NOT NULL, created_at BIGINT NOT NULL
);
CREATE INDEX pull_versions_pull ON pull_versions (pull_id);
CREATE TABLE stacks (id {id}, repo_id BIGINT NOT NULL, number BIGINT NOT NULL, creator_id BIGINT NOT NULL, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE TABLE reviews (
  id {id}, repo_id BIGINT NOT NULL, issue_id BIGINT NOT NULL, author_id BIGINT NOT NULL, state TEXT NOT NULL, body TEXT, commit_id TEXT,
  dismissed_by BIGINT NOT NULL DEFAULT 0, dismiss_message TEXT, remote_url TEXT NOT NULL DEFAULT '', created_at BIGINT NOT NULL, submitted_at BIGINT NOT NULL DEFAULT 0, updated_at BIGINT NOT NULL
);
CREATE INDEX reviews_issue ON reviews (issue_id);
CREATE TABLE threads (
  id {id}, repo_id BIGINT NOT NULL, issue_id BIGINT NOT NULL, path TEXT NOT NULL, resolved_by BIGINT NOT NULL DEFAULT 0, outdated BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL
);
CREATE INDEX threads_issue ON threads (issue_id);
CREATE TABLE review_requests (issue_id BIGINT NOT NULL, user_id BIGINT NOT NULL DEFAULT 0, team_id BIGINT NOT NULL DEFAULT 0, owner BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, PRIMARY KEY (issue_id, user_id, team_id));
CREATE TABLE viewed_files (issue_id BIGINT NOT NULL, user_id BIGINT NOT NULL, path TEXT NOT NULL, blob_id TEXT NOT NULL, PRIMARY KEY (issue_id, user_id, path));
CREATE TABLE rulesets (
  id {id}, owner_id BIGINT NOT NULL DEFAULT 0, repo_id BIGINT NOT NULL DEFAULT 0, name TEXT NOT NULL, target TEXT NOT NULL, enforcement TEXT NOT NULL,
  classic BIGINT NOT NULL DEFAULT 0, bypass TEXT, conditions TEXT, rules TEXT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE INDEX rulesets_repo ON rulesets (repo_id);
CREATE TABLE merge_queue (id {id}, repo_id BIGINT NOT NULL, issue_id BIGINT NOT NULL UNIQUE, base_ref TEXT NOT NULL, user_id BIGINT NOT NULL, method TEXT NOT NULL, state TEXT NOT NULL, group_id TEXT, ref TEXT, data TEXT, created_at BIGINT NOT NULL);

CREATE TABLE statuses (
  id {id}, repo_id BIGINT NOT NULL, commit_id TEXT NOT NULL, state TEXT NOT NULL, context TEXT NOT NULL, description TEXT, target_url TEXT, creator_id BIGINT NOT NULL, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE INDEX statuses_commit ON statuses (repo_id, commit_id);
CREATE TABLE check_suites (
  id {id}, repo_id BIGINT NOT NULL, head_branch TEXT, head_id TEXT NOT NULL, before TEXT, status TEXT NOT NULL, conclusion TEXT, app TEXT NOT NULL, app_id BIGINT NOT NULL DEFAULT 0, run_id BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE INDEX check_suites_head ON check_suites (repo_id, head_id);
CREATE TABLE check_runs (
  id {id}, suite_id BIGINT NOT NULL, repo_id BIGINT NOT NULL, head_id TEXT NOT NULL, name TEXT NOT NULL, status TEXT NOT NULL, conclusion TEXT, external_id TEXT, details_url TEXT,
  title TEXT, summary TEXT, body TEXT, annotations TEXT, actions TEXT, app TEXT NOT NULL, app_id BIGINT NOT NULL DEFAULT 0, job_id BIGINT NOT NULL DEFAULT 0,
  started_at BIGINT NOT NULL DEFAULT 0, completed_at BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL
);
CREATE INDEX check_runs_head ON check_runs (repo_id, head_id);
CREATE INDEX check_runs_suite ON check_runs (suite_id);
CREATE INDEX check_runs_job ON check_runs (job_id);

CREATE TABLE releases (
  id {id}, repo_id BIGINT NOT NULL, tag TEXT NOT NULL, target TEXT, name TEXT, body TEXT, draft BIGINT NOT NULL, prerelease BIGINT NOT NULL, latest TEXT, immutable BIGINT NOT NULL DEFAULT 0,
  author_id BIGINT NOT NULL, discussion_id BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, published_at BIGINT NOT NULL DEFAULT 0, updated_at BIGINT NOT NULL
);
CREATE INDEX releases_repo ON releases (repo_id, tag);
CREATE TABLE assets (
  id {id}, repo_id BIGINT NOT NULL, release_id BIGINT NOT NULL, name TEXT NOT NULL, label TEXT, content_type TEXT NOT NULL, size BIGINT NOT NULL, digest TEXT, blob TEXT NOT NULL,
  downloads BIGINT NOT NULL DEFAULT 0, uploader_id BIGINT NOT NULL, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE INDEX assets_release ON assets (release_id);
CREATE TABLE uploads (id {id}, token TEXT NOT NULL UNIQUE, user_id BIGINT NOT NULL, repo_id BIGINT NOT NULL DEFAULT 0, name TEXT NOT NULL, content_type TEXT NOT NULL, size BIGINT NOT NULL, blob TEXT NOT NULL, created_at BIGINT NOT NULL);

CREATE TABLE hooks (
  id {id}, repo_id BIGINT NOT NULL DEFAULT 0, org_id BIGINT NOT NULL DEFAULT 0, app_id BIGINT NOT NULL DEFAULT 0, url TEXT NOT NULL, content_type TEXT NOT NULL, secret TEXT, insecure BIGINT NOT NULL DEFAULT 0,
  events TEXT, active BIGINT NOT NULL, last_code BIGINT NOT NULL DEFAULT 0, last_message TEXT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE INDEX hooks_repo ON hooks (repo_id);
CREATE TABLE deliveries (
  id {id}, hook_id BIGINT NOT NULL, guid TEXT NOT NULL, event TEXT NOT NULL, action TEXT, redelivery BIGINT NOT NULL DEFAULT 0, status TEXT, code BIGINT NOT NULL DEFAULT 0, duration BIGINT NOT NULL DEFAULT 0,
  url TEXT, request_headers TEXT, payload TEXT, response_headers TEXT, response TEXT, repo_id BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL
);
CREATE INDEX deliveries_hook ON deliveries (hook_id, id);
CREATE TABLE events (
  id {id}, kind TEXT NOT NULL, actor_id BIGINT NOT NULL, repo_id BIGINT NOT NULL, org_id BIGINT NOT NULL DEFAULT 0, public BIGINT NOT NULL, payload TEXT, created_at BIGINT NOT NULL
);
CREATE INDEX events_actor ON events (actor_id, id);
CREATE INDEX events_repo ON events (repo_id, id);
CREATE TABLE activity (
  id {id}, repo_id BIGINT NOT NULL, actor_id BIGINT NOT NULL, ref TEXT NOT NULL, before TEXT NOT NULL, after TEXT NOT NULL, kind TEXT NOT NULL, created_at BIGINT NOT NULL
);
CREATE INDEX activity_repo ON activity (repo_id, id);
CREATE TABLE notifications (
  id {id}, user_id BIGINT NOT NULL, repo_id BIGINT NOT NULL, kind TEXT NOT NULL, subject_id BIGINT NOT NULL, title TEXT NOT NULL, reason TEXT NOT NULL, unread BIGINT NOT NULL, done BIGINT NOT NULL DEFAULT 0, saved BIGINT NOT NULL DEFAULT 0,
  comment_id BIGINT NOT NULL DEFAULT 0, read_at BIGINT NOT NULL DEFAULT 0, updated_at BIGINT NOT NULL
);
CREATE UNIQUE INDEX notifications_subject ON notifications (user_id, kind, subject_id);
CREATE TABLE subscriptions (user_id BIGINT NOT NULL, kind TEXT NOT NULL, subject_id BIGINT NOT NULL, reason TEXT NOT NULL, ignored BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, PRIMARY KEY (user_id, kind, subject_id));
CREATE INDEX subscriptions_subject ON subscriptions (kind, subject_id);

CREATE TABLE categories (
  id {id}, repo_id BIGINT NOT NULL, name TEXT NOT NULL, slug TEXT NOT NULL, emoji TEXT, description TEXT, format TEXT NOT NULL, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE TABLE discussions (
  id {id}, repo_id BIGINT NOT NULL, number BIGINT NOT NULL, category_id BIGINT NOT NULL, title TEXT NOT NULL, body TEXT, author_id BIGINT NOT NULL, state TEXT NOT NULL, reason TEXT, locked BIGINT NOT NULL DEFAULT 0, lock_reason TEXT,
  answer_id BIGINT NOT NULL DEFAULT 0, answered_by BIGINT NOT NULL DEFAULT 0, answered_at BIGINT NOT NULL DEFAULT 0, comments BIGINT NOT NULL DEFAULT 0, votes BIGINT NOT NULL DEFAULT 0, pinned BIGINT NOT NULL DEFAULT 0, poll TEXT,
  edited_at BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL, closed_at BIGINT NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX discussions_number ON discussions (repo_id, number);
CREATE TABLE discussion_labels (discussion_id BIGINT NOT NULL, label_id BIGINT NOT NULL, PRIMARY KEY (discussion_id, label_id));
CREATE TABLE votes (kind TEXT NOT NULL, subject_id BIGINT NOT NULL, user_id BIGINT NOT NULL, option BIGINT NOT NULL DEFAULT 0, PRIMARY KEY (kind, subject_id, user_id));

CREATE TABLE projects (
  id {id}, owner_id BIGINT NOT NULL, number BIGINT NOT NULL, title TEXT NOT NULL, description TEXT, readme TEXT, public BIGINT NOT NULL, closed BIGINT NOT NULL DEFAULT 0, template BIGINT NOT NULL DEFAULT 0, creator_id BIGINT NOT NULL,
  created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL, closed_at BIGINT NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX projects_number ON projects (owner_id, number);
CREATE TABLE project_repos (project_id BIGINT NOT NULL, repo_id BIGINT NOT NULL, PRIMARY KEY (project_id, repo_id));
CREATE TABLE project_fields (id {id}, project_id BIGINT NOT NULL, name TEXT NOT NULL, data_type TEXT NOT NULL, options TEXT, position BIGINT NOT NULL, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE INDEX project_fields_project ON project_fields (project_id);
CREATE TABLE project_items (
  id {id}, project_id BIGINT NOT NULL, kind TEXT NOT NULL, issue_id BIGINT NOT NULL DEFAULT 0, title TEXT, body TEXT, creator_id BIGINT NOT NULL, archived BIGINT NOT NULL DEFAULT 0, position BIGINT NOT NULL, data TEXT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE INDEX project_items_project ON project_items (project_id);
CREATE INDEX project_items_issue ON project_items (issue_id);
CREATE TABLE project_views (id {id}, project_id BIGINT NOT NULL, number BIGINT NOT NULL, name TEXT NOT NULL, layout TEXT NOT NULL, filter TEXT, data TEXT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);

CREATE TABLE snippets (
  id {id}, uid TEXT NOT NULL UNIQUE, owner_id BIGINT NOT NULL, description TEXT, public BIGINT NOT NULL, dir TEXT NOT NULL, format TEXT NOT NULL, fork_of BIGINT NOT NULL DEFAULT 0, comments BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE INDEX snippets_owner ON snippets (owner_id);
CREATE TABLE snippet_stars (user_id BIGINT NOT NULL, snippet_id BIGINT NOT NULL, created_at BIGINT NOT NULL, PRIMARY KEY (user_id, snippet_id));

CREATE TABLE apps (
  id {id}, kind TEXT NOT NULL, owner_id BIGINT NOT NULL, name TEXT NOT NULL, slug TEXT NOT NULL UNIQUE, description TEXT, website TEXT, callbacks TEXT, client_id TEXT NOT NULL UNIQUE, secret_hash TEXT, secret_tail TEXT, public_client BIGINT NOT NULL DEFAULT 0,
  device_flow BIGINT NOT NULL DEFAULT 0, permissions TEXT, events TEXT, public BIGINT NOT NULL DEFAULT 1, keys TEXT, bot_id BIGINT NOT NULL DEFAULT 0, hook_id BIGINT NOT NULL DEFAULT 0, builtin BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE TABLE grants (id {id}, app_id BIGINT NOT NULL, user_id BIGINT NOT NULL, scopes TEXT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE UNIQUE INDEX grants_pair ON grants (app_id, user_id);
CREATE TABLE installations (id {id}, app_id BIGINT NOT NULL, owner_id BIGINT NOT NULL, all_repos BIGINT NOT NULL, permissions TEXT, events TEXT, suspended_at BIGINT NOT NULL DEFAULT 0, suspended_by BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE TABLE installation_repos (installation_id BIGINT NOT NULL, repo_id BIGINT NOT NULL, PRIMARY KEY (installation_id, repo_id));

CREATE TABLE workflows (id {id}, repo_id BIGINT NOT NULL, path TEXT NOT NULL, name TEXT NOT NULL, state TEXT NOT NULL, next_run BIGINT NOT NULL DEFAULT 0, crons TEXT, error TEXT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE UNIQUE INDEX workflows_path ON workflows (repo_id, path);
CREATE TABLE runs (
  id {id}, repo_id BIGINT NOT NULL, workflow_id BIGINT NOT NULL, number BIGINT NOT NULL, attempt BIGINT NOT NULL, title TEXT NOT NULL, event TEXT NOT NULL, ref TEXT, head_branch TEXT, head_id TEXT NOT NULL, head_repo_id BIGINT NOT NULL DEFAULT 0, path TEXT, source TEXT,
  status TEXT NOT NULL, conclusion TEXT, actor_id BIGINT NOT NULL, trigger_id BIGINT NOT NULL, payload TEXT, inputs TEXT, issue_id BIGINT NOT NULL DEFAULT 0, suite_id BIGINT NOT NULL DEFAULT 0, concurrency TEXT, cancel_running BIGINT NOT NULL DEFAULT 0, trusted BIGINT NOT NULL DEFAULT 1, permissions TEXT, error TEXT,
  created_at BIGINT NOT NULL, started_at BIGINT NOT NULL DEFAULT 0, updated_at BIGINT NOT NULL
);
CREATE INDEX runs_repo ON runs (repo_id, id);
CREATE INDEX runs_head ON runs (repo_id, head_id);
CREATE INDEX runs_status ON runs (status);
CREATE TABLE jobs (
  id {id}, run_id BIGINT NOT NULL, repo_id BIGINT NOT NULL, attempt BIGINT NOT NULL, key TEXT NOT NULL, name TEXT NOT NULL, needs TEXT, spec TEXT, matrix TEXT, status TEXT NOT NULL, conclusion TEXT, labels TEXT, runner_id BIGINT NOT NULL DEFAULT 0, runner_name TEXT, steps TEXT, outputs TEXT,
  environment TEXT, deployment_id BIGINT NOT NULL DEFAULT 0, concurrency TEXT, token_hash TEXT, launched_at BIGINT NOT NULL DEFAULT 0, handle TEXT, permissions TEXT, data TEXT, created_at BIGINT NOT NULL, started_at BIGINT NOT NULL DEFAULT 0, completed_at BIGINT NOT NULL DEFAULT 0, beat_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX jobs_run ON jobs (run_id);
CREATE INDEX jobs_status ON jobs (status);
CREATE TABLE artifacts (id {id}, repo_id BIGINT NOT NULL, run_id BIGINT NOT NULL, name TEXT NOT NULL, size BIGINT NOT NULL, blob TEXT NOT NULL, digest TEXT, expired BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL, expires_at BIGINT NOT NULL);
CREATE INDEX artifacts_run ON artifacts (run_id);
CREATE TABLE caches (id {id}, repo_id BIGINT NOT NULL, ref TEXT NOT NULL, key TEXT NOT NULL, version TEXT NOT NULL, size BIGINT NOT NULL, blob TEXT NOT NULL, created_at BIGINT NOT NULL, used_at BIGINT NOT NULL);
CREATE INDEX caches_key ON caches (repo_id, key);
CREATE TABLE secrets (id {id}, kind TEXT NOT NULL, owner_id BIGINT NOT NULL DEFAULT 0, repo_id BIGINT NOT NULL DEFAULT 0, environment_id BIGINT NOT NULL DEFAULT 0, name TEXT NOT NULL, value TEXT NOT NULL, visibility TEXT, repos TEXT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE UNIQUE INDEX secrets_name ON secrets (kind, owner_id, repo_id, environment_id, name);
CREATE TABLE runners (id {id}, owner_id BIGINT NOT NULL DEFAULT 0, repo_id BIGINT NOT NULL DEFAULT 0, name TEXT NOT NULL, os TEXT, arch TEXT, version TEXT, labels TEXT, token_hash TEXT NOT NULL UNIQUE, ephemeral BIGINT NOT NULL DEFAULT 0, busy BIGINT NOT NULL DEFAULT 0, seen_at BIGINT NOT NULL, created_at BIGINT NOT NULL);
CREATE TABLE environments (id {id}, repo_id BIGINT NOT NULL, name TEXT NOT NULL, wait_minutes BIGINT NOT NULL DEFAULT 0, reviewers TEXT, no_self_review BIGINT NOT NULL DEFAULT 0, branch_policy TEXT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE UNIQUE INDEX environments_name ON environments (repo_id, name);
CREATE TABLE deployments (id {id}, repo_id BIGINT NOT NULL, ref TEXT NOT NULL, commit_id TEXT NOT NULL, task TEXT NOT NULL, environment TEXT NOT NULL, description TEXT, payload TEXT, transient BIGINT NOT NULL DEFAULT 0, production BIGINT NOT NULL DEFAULT 0, creator_id BIGINT NOT NULL, job_id BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE INDEX deployments_repo ON deployments (repo_id, id);
CREATE TABLE deployment_statuses (id {id}, deployment_id BIGINT NOT NULL, state TEXT NOT NULL, description TEXT, target_url TEXT, log_url TEXT, environment_url TEXT, environment TEXT, creator_id BIGINT NOT NULL, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE INDEX deployment_statuses_dep ON deployment_statuses (deployment_id);

CREATE TABLE packages (id {id}, owner_id BIGINT NOT NULL, repo_id BIGINT NOT NULL DEFAULT 0, kind TEXT NOT NULL, name TEXT NOT NULL, lower_name TEXT NOT NULL, visibility TEXT NOT NULL, meta TEXT, deleted_at BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE UNIQUE INDEX packages_name ON packages (owner_id, kind, lower_name);
CREATE TABLE package_versions (id {id}, package_id BIGINT NOT NULL, version TEXT NOT NULL, meta TEXT, tags TEXT, creator_id BIGINT NOT NULL, downloads BIGINT NOT NULL DEFAULT 0, deleted_at BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE UNIQUE INDEX package_versions_v ON package_versions (package_id, version);
CREATE TABLE package_files (id {id}, package_id BIGINT NOT NULL, version_id BIGINT NOT NULL DEFAULT 0, name TEXT NOT NULL, size BIGINT NOT NULL, sha1 TEXT, sha256 TEXT, sha512 TEXT, md5 TEXT, media_type TEXT, blob TEXT NOT NULL, created_at BIGINT NOT NULL);
CREATE INDEX package_files_v ON package_files (version_id);
CREATE INDEX package_files_p ON package_files (package_id, sha256);
CREATE INDEX package_files_b ON package_files (blob);
CREATE INDEX packages_repo ON packages (repo_id);

CREATE TABLE sites (id {id}, repo_id BIGINT NOT NULL UNIQUE, source TEXT NOT NULL, branch TEXT, path TEXT, domain TEXT, https BIGINT NOT NULL DEFAULT 1, public BIGINT NOT NULL DEFAULT 1, dir TEXT, commit_id TEXT, status TEXT, error TEXT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE TABLE site_builds (id {id}, repo_id BIGINT NOT NULL, status TEXT NOT NULL, error TEXT, commit_id TEXT, pusher_id BIGINT NOT NULL, duration BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE TABLE lfs_objects (repo_id BIGINT NOT NULL, oid TEXT NOT NULL, size BIGINT NOT NULL, created_at BIGINT NOT NULL, PRIMARY KEY (repo_id, oid));
CREATE TABLE lfs_locks (id {id}, repo_id BIGINT NOT NULL, path TEXT NOT NULL, ref TEXT, user_id BIGINT NOT NULL, created_at BIGINT NOT NULL);
CREATE UNIQUE INDEX lfs_locks_path ON lfs_locks (repo_id, path);

CREATE TABLE alerts (
  id {id}, kind TEXT NOT NULL, repo_id BIGINT NOT NULL, number BIGINT NOT NULL, key TEXT NOT NULL, state TEXT NOT NULL, title TEXT NOT NULL, severity TEXT, path TEXT, line BIGINT NOT NULL DEFAULT 0, commit_id TEXT, ref TEXT, data TEXT, resolution TEXT, resolved_by BIGINT NOT NULL DEFAULT 0, comment TEXT,
  resolved_at BIGINT NOT NULL DEFAULT 0, fixed_at BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL
);
CREATE UNIQUE INDEX alerts_key ON alerts (kind, repo_id, key);
CREATE TABLE analyses (id {id}, repo_id BIGINT NOT NULL, tool TEXT NOT NULL, tool_version TEXT, ref TEXT NOT NULL, commit_id TEXT NOT NULL, category TEXT, results BIGINT NOT NULL, rules BIGINT NOT NULL, sarif_id TEXT NOT NULL, blob TEXT, error TEXT, created_at BIGINT NOT NULL);
CREATE TABLE manifests (id {id}, repo_id BIGINT NOT NULL, path TEXT NOT NULL, ecosystem TEXT NOT NULL, blob_id TEXT NOT NULL, deps TEXT, updated_at BIGINT NOT NULL);
CREATE UNIQUE INDEX manifests_path ON manifests (repo_id, path);
CREATE TABLE advisories (id {id}, repo_id BIGINT NOT NULL, uid TEXT NOT NULL UNIQUE, cve TEXT, summary TEXT NOT NULL, description TEXT, severity TEXT, cvss TEXT, cwes TEXT, packages TEXT, state TEXT NOT NULL, author_id BIGINT NOT NULL, credits TEXT, reported BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL, published_at BIGINT NOT NULL DEFAULT 0, closed_at BIGINT NOT NULL DEFAULT 0);

CREATE TABLE agent_runs (id {id}, repo_id BIGINT NOT NULL, kind TEXT NOT NULL, agent TEXT NOT NULL, issue_id BIGINT NOT NULL DEFAULT 0, job_id BIGINT NOT NULL DEFAULT 0, head_id TEXT, user_id BIGINT NOT NULL DEFAULT 0, status TEXT NOT NULL, message TEXT, result TEXT, review_id BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, started_at BIGINT NOT NULL DEFAULT 0, done_at BIGINT NOT NULL DEFAULT 0);
CREATE INDEX agent_runs_issue ON agent_runs (issue_id, id);
CREATE INDEX agent_runs_repo ON agent_runs (repo_id, id);
CREATE TABLE imports (id {id}, user_id BIGINT NOT NULL, repo_id BIGINT NOT NULL, url TEXT NOT NULL, options TEXT, secret TEXT, status TEXT NOT NULL, step TEXT, message TEXT, report TEXT,
  since BIGINT NOT NULL DEFAULT 0, last_event BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL, done_at BIGINT NOT NULL DEFAULT 0);
CREATE INDEX imports_repo ON imports (repo_id);
CREATE INDEX comments_remote ON comments (repo_id, remote_url) WHERE remote_url<>'';
CREATE INDEX reviews_remote ON reviews (repo_id, remote_url) WHERE remote_url<>'';
CREATE TABLE fed_follows (id {id}, kind TEXT NOT NULL, local_id BIGINT NOT NULL, actor_url TEXT NOT NULL, inbox TEXT NOT NULL, name TEXT, state TEXT NOT NULL DEFAULT '', activity TEXT, created_at BIGINT NOT NULL);
CREATE UNIQUE INDEX fed_follows_one ON fed_follows (kind, local_id, actor_url);
CREATE INDEX fed_follows_actor ON fed_follows (actor_url);
CREATE TABLE fed_notes (id {id}, uid TEXT NOT NULL UNIQUE, user_id BIGINT NOT NULL, context TEXT NOT NULL, inbox TEXT NOT NULL, body TEXT NOT NULL, title TEXT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE INDEX fed_notes_context ON fed_notes (context);
CREATE TABLE fed_news (id {id}, user_id BIGINT NOT NULL, kind TEXT NOT NULL, actor TEXT NOT NULL, actor_url TEXT NOT NULL, url TEXT NOT NULL, context TEXT, title TEXT NOT NULL, body TEXT, unread BIGINT NOT NULL DEFAULT 1, created_at BIGINT NOT NULL);
CREATE INDEX fed_news_user ON fed_news (user_id, id);
CREATE TABLE fed_pulls (id {id}, repo_id BIGINT NOT NULL, branch TEXT NOT NULL, user_id BIGINT NOT NULL, target TEXT NOT NULL, inbox TEXT NOT NULL, uid TEXT NOT NULL UNIQUE, ticket TEXT, title TEXT NOT NULL, created_at BIGINT NOT NULL);
CREATE INDEX fed_pulls_from ON fed_pulls (repo_id, branch);
CREATE TABLE fed_forks (repo_id BIGINT PRIMARY KEY, actor_url TEXT NOT NULL, clone_url TEXT NOT NULL, name TEXT NOT NULL);
CREATE TABLE fed_seen (url TEXT PRIMARY KEY, created_at BIGINT NOT NULL);
CREATE TABLE fed_hosts (host TEXT PRIMARY KEY, name TEXT, software TEXT, state TEXT, last_error TEXT, seen_at BIGINT NOT NULL);
CREATE TABLE traffic (repo_id BIGINT NOT NULL, day BIGINT NOT NULL, kind TEXT NOT NULL, page TEXT NOT NULL, referrer TEXT NOT NULL, who TEXT NOT NULL, n BIGINT NOT NULL, PRIMARY KEY (repo_id, day, kind, page, referrer, who));
CREATE TABLE queue (id {id}, kind TEXT NOT NULL, key TEXT NOT NULL DEFAULT '', payload TEXT, run_at BIGINT NOT NULL, tries BIGINT NOT NULL DEFAULT 0, error TEXT, created_at BIGINT NOT NULL);
CREATE INDEX queue_due ON queue (run_at);
CREATE TABLE audit (id {id}, actor_id BIGINT NOT NULL, org_id BIGINT NOT NULL DEFAULT 0, repo_id BIGINT NOT NULL DEFAULT 0, action TEXT NOT NULL, data TEXT, ip TEXT, created_at BIGINT NOT NULL);
CREATE TABLE invites (id {id}, code TEXT NOT NULL UNIQUE, email TEXT, org_id BIGINT NOT NULL DEFAULT 0, role TEXT, inviter_id BIGINT NOT NULL, used_by BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL);
CREATE TABLE replies (id {id}, user_id BIGINT NOT NULL, title TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE autolinks (id {id}, repo_id BIGINT NOT NULL, prefix TEXT NOT NULL, template TEXT NOT NULL, alphanumeric BIGINT NOT NULL, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL);
CREATE TABLE properties (id {id}, org_id BIGINT NOT NULL, name TEXT NOT NULL, value_type TEXT NOT NULL, required BIGINT NOT NULL, default_value TEXT, description TEXT, allowed TEXT, editable_by TEXT);
CREATE UNIQUE INDEX properties_name ON properties (org_id, name)
`, `
ALTER TABLE audit ADD COLUMN actor TEXT NOT NULL DEFAULT ''
`, `
ALTER TABLE workflows ADD COLUMN cron_by BIGINT NOT NULL DEFAULT 0
`, `
ALTER TABLE invites ADD COLUMN sealed TEXT NOT NULL DEFAULT ''
`, `
ALTER TABLE emails ADD COLUMN sent_at BIGINT NOT NULL DEFAULT 0
`, `
ALTER TABLE snippets ADD COLUMN files TEXT NOT NULL DEFAULT ''
`}
