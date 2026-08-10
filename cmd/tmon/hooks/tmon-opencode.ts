// tmon-opencode.ts — tmon <-> opencode status bridge.
//
// Installed by `tmon hooks install opencode` into ~/.config/opencode/plugins/.
// OpenCode auto-loads every .ts file there at startup; no config merge and
// no trust ceremony are needed.
//
// This plugin is a passive observer: it never blocks or modifies tool
// calls. On lifecycle events it writes one small JSON state file per
// session under the tmon hook state dir, keyed by the session id. The tmon
// opencode connector pairs those files to running opencode processes by
// working directory, which gives the dashboard exact working / blocked /
// idle states, running tool names, the session title, and the context
// usage (tokens + window %).
//
// All events are handled through the catch-all `event` hook (keyed by
// event.type) rather than individual hook names: the event stream is the
// stable surface, and it keeps this plugin working across opencode
// versions that rename or add specific hooks.
//
// Restart opencode for the plugin to load.

import { existsSync, mkdirSync, unlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";

// Install renders the state dir here as a JSON string literal, so the
// quotes live in the replacement, not in this template.
const STATE_DIR = __TMON_HOOK_STATE_DIR__;

export const TmonOpenCode = async ({ directory }) => {
  // Per-session accumulated state; every event patches it and rewrites the
  // whole JSON file, so a usage-only update never clobbers the current
  // status (and vice versa).
  const sessions = new Map();

  const write = (id, patch) => {
    if (!id) return;
    const s = sessions.get(id) || { status: "idle", detail: "started", cwd: directory || "" };
    Object.assign(s, patch);
    sessions.set(id, s);
    try {
      mkdirSync(STATE_DIR, { recursive: true });
      writeFileSync(join(STATE_DIR, id + ".json"), JSON.stringify(s));
    } catch {
      // A state write must never break the agent.
    }
  };

  return {
    event: async ({ event }) => {
      const p = event.properties || {};
      switch (event.type) {
        case "session.created": {
          const info = p.info || {};
          if (!info.id) break;
          write(info.id, { status: "idle", detail: "started", cwd: info.directory || directory || "", title: info.title || "" });
          break;
        }
        case "session.updated": {
          // Title/directory refreshes must never revert a live status:
          // they can arrive after `session.status busy`, so only merge
          // the fields the event actually carries.
          const info = p.info || {};
          if (!info.id) break;
          const patch: Record<string, string> = {};
          if (info.title) patch.title = info.title;
          if (info.directory) patch.cwd = info.directory;
          write(info.id, patch);
          break;
        }
        case "session.status": {
          const st = p.status && p.status.type;
          if (st === "busy") write(p.sessionID, { status: "working", detail: "running" });
          else if (st === "idle") write(p.sessionID, { status: "idle", detail: "turn-complete" });
          else if (st === "retry") write(p.sessionID, { status: "working", detail: "retry" });
          break;
        }
        case "message.part.updated": {
          const part = p.part || {};
          if (part.type !== "tool") break;
          const st = part.state && part.state.status;
          const tool = part.tool || "running";
          if (st === "running") write(part.sessionID, { status: "working", detail: "tool:" + tool });
          else if (st === "completed") write(part.sessionID, { status: "working", detail: "done:" + tool });
          else if (st === "error") write(part.sessionID, { status: "working", detail: "failed:" + tool });
          break;
        }
        case "message.updated": {
          // An assistant message carries the token snapshot of that API
          // call (input = whole context sent), so the latest one is the
          // current context usage — same "latest block, not a sum" rule as
          // Claude transcripts. Status is left untouched here.
          const info = p.info || {};
          if (info.role !== "assistant") break;
          const t = info.tokens || {};
          const tokens =
            (t.input || 0) + (t.output || 0) + (t.reasoning || 0) +
            ((t.cache && t.cache.read) || 0) + ((t.cache && t.cache.write) || 0);
          if (!tokens) break;
          write(info.sessionID, { tokens, model: info.modelID || "" });
          break;
        }
        case "permission.updated":
        case "permission.asked":
          write(p.sessionID, { status: "blocked", detail: "waiting:permission" });
          break;
        case "session.idle":
          write(p.sessionID, { status: "idle", detail: "turn-complete" });
          break;
        case "session.error":
          write(p.sessionID, { status: "idle", detail: "error" });
          break;
        case "session.deleted": {
          const id = (p.info && p.info.id) || p.sessionID;
          sessions.delete(id);
          try {
            const f = join(STATE_DIR, id + ".json");
            if (existsSync(f)) unlinkSync(f);
          } catch {
            // Best-effort cleanup.
          }
          break;
        }
      }
    },
  };
};
