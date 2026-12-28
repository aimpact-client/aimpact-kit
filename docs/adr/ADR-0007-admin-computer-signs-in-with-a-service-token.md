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
- token 不設到期日。電腦遺失或懷疑外洩時，在 Cloudflare 停用或更換 Secret，立即生效。
- Access 規則使用 Service Auth，只列出這一組 token，不接受帳號裡的其他 token。
- Worker 只相信 `ctx.access.getIdentity()`。缺少需要的欄位就拒絕，也不讀取未驗證的 `Cf-Access-Jwt-Assertion`。

## 原因

- Access 的 managed OAuth 也能讓程式登入，但授權到期後仍要有人重新登入，同步會在沒人的時候停下。
- 有期限的 token 要靠 Cloudflare 登入來延長，而那個登入本身也會到期，問題又回到原點。
- 同一個鑰匙圈已經存著 Cloudflare 登入，它能修改整個帳號。另外做一個權限較小的同步身分，擋不住拿到這台電腦的人。

## 限制

- 拿到 Client ID 和 Secret 的人，可以用老闆的身分讀寫全部資料，直到 token 被停用。
- **還沒在真的帳號上驗證。** Cloudflare 的文件說 `get-identity` 會提供 `service_token_id` 和 `service_token_status`，型別定義說 `getIdentity()` 的結果與它相同，但沒有明確說明用 service token 登入時的內容。測試項目在[方案](../company-platform-plan.md)第 11 節。
- 測試結果若沒有這兩個欄位，就改成驗證 `Cf-Access-Jwt-Assertion` 的簽章，人和 token 都從那裡讀，不同時保留兩種做法。

## 沒有採用

- managed OAuth：見上。它仍是店員桌面 App 登入的候選做法。
- 把 Worker 的一條路徑開放給自訂金鑰：等於自己寫驗證，違反[連線安全交給 Cloudflare](../company-platform-plan.md) 的原則。
