---
schemaVersion: archcontext.adr/v1
title: "Gmail 和 AI 擬稿只在 Admin 電腦執行，產品不寄信"
decidedAt: 2026-12-28
appliesTo:
  - app
  - models
  - pi
---

# ADR-0004 · Gmail 和 AI 擬稿只在 Admin 電腦執行，產品不寄信

## 決定

- Gmail 同步、分類、擬稿和寫入 Gmail 草稿，都由 Admin 電腦上的桌面 App 執行。Worker 不持有 Gmail 授權，也不呼叫模型。
- Gmail 授權、自動擬稿用的模型金鑰、Cloudflare 登入和同步用的 service token Secret，只存在 Admin 電腦的系統鑰匙圈。
- 自動擬稿的模型沒有任何工具。每個 Pi 在第一次使用和更新後，都要通過 `models.CheckPi`。
- 產品沒有寄信功能。人在 Gmail 裡檢查草稿後自己送出。
- 店員電腦上的 agent 由店員自由使用，用店員的身分向 Worker 讀資料。

## 原因

來信內容由陌生人撰寫，可能包含指令。Admin 電腦握有全部資料，在上面執行的模型不能有工具。寄信無法收回，所以最後一步留給人。

## 限制

Admin 電腦關機時，新信同步、AI 擬稿和寫入 Gmail 會暫停，開機後繼續。畫面要顯示上次同步時間。

另外提供的 `gmail-mcp/` 是選用功能。啟用後，Gmail 授權會另存一份在公司的 Cloudflare 帳號。
