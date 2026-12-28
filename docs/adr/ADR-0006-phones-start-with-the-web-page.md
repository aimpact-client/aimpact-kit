---
schemaVersion: archcontext.adr/v1
title: "手機先用網頁版"
decidedAt: 2026-12-28
appliesTo:
  - hub
---

# ADR-0006 · 手機先用網頁版

## 決定

- 手機用瀏覽器打開 `hub/` 的 Worker 所提供的網頁，經過 Access 登入，可以加到主畫面。
- 網頁和資料都在公司的 Cloudflare 帳號，不經過 Tunnel，也不依賴店裡的電腦。
- 手機負責看信、改草稿和客戶檔案，不執行 agent。

## 原因

員工不用安裝，更新也不用重裝。TestFlight 每個版本最多用 90 天，團隊以外的測試者還要等 Apple 審核第一個版本。Android 可以直接發 APK，日後需要時再加；它和網頁讀寫同一份資料，不影響這個決定。

## Retired Options

- 替每家公司產生一個 App：App Store 審核指南 4.2.6 會退回這類由範本服務代為提交的 App。以後若做原生 App，只做一個共用的，登入後進入自己的公司。
