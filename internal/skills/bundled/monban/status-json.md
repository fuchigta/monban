# monban status --json の読み方

`monban status --json` は、設定が無い・壊れている・予算を取得できないときも JSON を返し、終了コードは 0。
判断には `state` を使い、細部は `budget` と `window` を見る。時刻は RFC 3339（タイムゾーン付き）。
`schema_version` が 2 でなければ、項目の意味が変わっている可能性がある。

## 例（予算のソフトリミット到達）

```json
{
  "schema_version": 2,
  "state": "budget_near",
  "resume_at": "2026-12-23T00:00:00+09:00",
  "now": "2026-12-22T21:40:00+09:00",
  "config": {"path": "/home/me/.config/monban/config.toml", "status": "ok"},
  "budget": {
    "status": "near",
    "spend_usd": 8.4,
    "soft_limit_usd": 8,
    "hard_limit_usd": 10,
    "remaining_usd": 1.6,
    "reset_at": "2026-12-23T00:00:00+09:00",
    "window_start": "2026-12-22T00:00:12+09:00",
    "on_hard": "sleep",
    "fail_mode": "open"
  },
  "window": {
    "status": "clear",
    "until": null,
    "next_start": "2026-12-23T09:00:00+09:00",
    "next_end": "2026-12-23T18:00:00+09:00",
    "lead_minutes": 30
  }
}
```

## state

複数当てはまるときは、表の上にあるものが選ばれる。

| state | 意味 | フックの動き |
|---|---|---|
| `unconfigured` | 設定ファイルが無い（`config.status` が `not_found` / `unavailable`） | 何もしない |
| `config_error` | 設定ファイルが不正（`config.error` に理由） | `fail_mode` が `closed` と読み取れるか中身が分からなければ拒否、それ以外はユーザーに警告して止めない |
| `bypassed` | 人間が monban を解除している | 何もしない |
| `inactive` | `guard.require_env` が不成立で、このセッションには効かない | 何もしない |
| `window_active` | 禁止時間帯の中 | ツール実行を待たせる / 拒否する（`window.mode`） |
| `budget_exhausted` | 予算のハードリミット到達 | ツール実行を待たせる / 拒否する（`budget.on_hard`） |
| `budget_near` | 予算のソフトリミット到達 | まだ止めない |
| `window_soon` | 禁止時間帯の開始が `window.lead_minutes` 分以内 | まだ止めない |
| `budget_unavailable` | 予算を確認できない（LiteLLM から取得できない、`window_reset` の新しいウィンドウのベースラインを保存できない） | `budget.fail_mode` が `open` なら止めない、`closed` なら拒否 |
| `normal` | 上のどれでもない | 止めない |

`bypassed` と `inactive` のときも、`budget` と `window` には実際の値が入る。

## resume_at

「今止めたら、いつ再開すればよいか」。

- `window_active` / `budget_exhausted`: 止めている制約がすべて解ける時刻。両方が当てはまるときは遅い方。
- `budget_near` / `window_soon`: 予算のリセット時刻、または時間帯が明ける時刻。両方が当てはまるときは遅い方。
- それ以外、または時刻が分からないときは null。

## budget

| 項目 | 意味 |
|---|---|
| `status` | `ok` / `near` / `exhausted` / `no_limit`（ハード閾値が無い）/ `unavailable`（確認できない）/ `disabled`（予算チェックなし）/ `not_checked`（設定を読めない） |
| `spend_usd` | 今の spend。`window_reset` を使う設定では、その日の集計分 |
| `soft_limit_usd` / `hard_limit_usd` | ソフト / ハード閾値。無ければ null |
| `remaining_usd` | ハード閾値までの残り（0 未満にはならない） |
| `reset_at` | spend がリセットされる時刻。無ければ null（リセットされない予算） |
| `window_start` | monban 側の日毎集計の開始時刻（`window_reset` を使うときだけ） |
| `on_hard` | ハードリミットでの扱い（`sleep` / `deny`） |
| `fail_mode` | 予算を確認できないときの扱い（`open` / `closed`） |
| `error` | 確認できない理由 |

## window

| 項目 | 意味 |
|---|---|
| `status` | `active` / `soon` / `clear` / `none`（禁止時間帯の設定なし）/ `not_checked` |
| `mode` | `active` / `soon` のとき、その時間帯の扱い（`sleep` / `deny`） |
| `until` | `active` のとき時間帯が明ける時刻。隙間なく続く時間帯は最後まで通した終了時刻。8 日以内に明けなければ null |
| `next_start` / `next_end` | 次に始まる時間帯の開始と、それが明ける時刻（8 日先まで） |
| `lead_minutes` | 開始の何分前から `soon` にするか（`notify.window_lead_minutes`、0 なら `soon` にしない） |
