---
schemaVersion: archcontext.adr/v1
title: "Admin 電腦用 Access service token 登入，身分是老闆"
decidedAt: 2026-12-28
appliesTo:
  - hub
---

# ADR-0007 · Admin 電腦用 Access service token 登入，身分是老闆

## 決定

- 人用 Access 登入，到期後重新登入。Admin 電腦的背景同步改用一組 Access service token，不需要有人在場。
- 這組 token 對應到老闆。Worker 只在 `members.token_id` 存它的 Client ID，Secret 只存在 Admin 電腦的系統鑰匙圈。資料庫限制只有老闆能有 token。
- token 不設到期日。電腦遺失或懷疑外洩時，在 Cloudflare 停用或更換 Secret。實測停用後 3 秒內失效。
- Access 規則使用 Service Auth，只列出這一組 token，不接受帳號裡的其他 token。
- Worker 從 `Cf-Access-Jwt-Assertion` 讀取身分，先用 Cloudflare 的公開金鑰驗證簽章、發行者、對象和期限。有信箱的是人，有 `common_name` 的是 token。兩者走同一段程式，驗證用 `jose`，不自己寫。

## 原因

- Access 的 managed OAuth 也能讓程式登入，但授權到期後仍要有人重新登入，同步會在沒人的時候停下。
- 有期限的 token 要靠 Cloudflare 登入來延長，而那個登入本身也會到期，問題又回到原點。
- 同一個鑰匙圈已經存著 Cloudflare 登入，它能修改整個帳號。另外做一個權限較小的同步身分，擋不住拿到這台電腦的人。
- `ctx.access.getIdentity()` 只適用於人。在真的帳號上，用 service token 登入時它什麼都不回傳。
- 標頭本身不能相信。沒有 Access 保護時，客戶端自己寫的 `Cf-Access-Jwt-Assertion` 會原樣送到 Worker。

## 限制

- 拿到 Client ID 和 Secret 的人，可以用老闆的身分讀寫全部資料，直到 token 被停用。
- 部署時要設定公司的 Access 網址（`ACCESS_TEAM`）。沒有設定或設錯時，所有人都登不進去。
- Worker 會快取 Cloudflare 的公開金鑰。取不到金鑰時會回傳錯誤，不會放行。

## 沒有採用

- managed OAuth：見上。它仍是店員桌面 App 登入的候選做法。
- 把 Worker 的一條路徑開放給自訂金鑰：等於自己寫驗證，違反[連線安全交給 Cloudflare](../company-platform-plan.md) 的原則。
