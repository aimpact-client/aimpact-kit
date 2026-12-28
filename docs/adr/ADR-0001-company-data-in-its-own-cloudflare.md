---
schemaVersion: archcontext.adr/v1
title: "公司資料只有一份，放在公司自己的 Cloudflare 帳號"
decidedAt: 2026-12-28
appliesTo:
  - hub
  - mail
  - app
---

# ADR-0001 · 公司資料只有一份，放在公司自己的 Cloudflare 帳號

## 決定

- 每家公司用自己的 Cloudflare 帳號。D1 存信件、草稿、客戶檔案、成員和權限，是唯一可修改的一份。附件和報表需要時放 R2。
- 所有讀寫都經過 `hub/` 的 Worker。電腦和手機都是客戶端，只在記憶體裡暫存畫面用的資料。
- 登入交給 Cloudflare Access，Worker 從 `ctx.access` 取得登入者的信箱。沒有 Access 就一律拒絕。
- 草稿帶版本號。存檔時版本不是最新就拒絕，並回傳目前的內容。畫面列出兩份，由使用者選擇保留哪一份。客戶檔案的備註沿用同一規則。
- 客戶端每 5 秒詢問有沒有變動，沒有變動時只回 304。

## 原因

老闆的電腦關機時，其他人仍要能看信和改草稿，所以資料不能只在某台電腦上。每家公司用自己的帳號，我們就不必保管客戶的信件。

## 限制

- Cloudflare 技術上處理得到明文，授權畫面要寫清楚。
- 在 Worker 上直接啟用 Access 時，WebSocket 連不上，所以採用輪詢。
- 有 Static Assets 的 Worker 收不到 Access 的登入者資料，所以手機網頁由 Worker 自己回傳。

## Retired Options

- 本機的 Core Server（`kitd`）：電腦關機時手機就不能用，還要維護第二個程序。
- 自建加密 Relay 或要求安裝 Tailscale：登入和加密已由 Cloudflare 負責。
