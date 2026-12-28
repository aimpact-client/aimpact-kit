# Gmail 登入測試

確認 Gmail 授權過了 7 天仍然有效。這是[方案](../docs/company-platform-plan.md)第 0 期的「Gmail 登入」一項，只能在 macOS 上執行，通過後就可以刪除。

每次檢查都會更新授權，再建立、讀回並刪除一份寄給自己的草稿。程式不寄信，也不讀取信件內容。

## 準備 Google Cloud 專案

用開發專用的專案，不要和試點共用。未驗證的專案一生只能授權 100 個使用者，名額不會恢復。

1. 在 [Google Cloud](https://console.cloud.google.com/) 建立專案，啟用 Gmail API。
2. 設定 OAuth 同意畫面，使用者類型選「外部」（External），個人和 Workspace 信箱才都能授權。
3. **把發布狀態改成 In production。** 停在 Testing 的話，授權 7 天後一定失效。測試不需要先通過 Google 審核。授權前請在主控台再確認一次，因為工具不一定看得出專案還在 Testing。
4. 建立 OAuth 用戶端，類型選「電腦版應用程式」（Desktop app），下載 JSON。這個檔案不要放進 repo，也不要貼到對話裡。

## 測試

在要測試的 Mac 上，用個人信箱和 Workspace 信箱各執行一次：

```bash
go run ./gmail-check sign-in ~/Downloads/client_secret.json
```

把路徑換成實際下載的檔案，它的檔名通常比較長。第二次執行時，要在 Google 的畫面選另一個信箱。兩個信箱都授權後，JSON 就可以刪除。

瀏覽器必須是這台 Mac 上的，因為 Google 會把結果送回這台電腦。用手機打開網址沒有用。

瀏覽器會顯示「Google 尚未驗證這個應用程式」，因為專案沒有送審。確認是自己的專案後，從「進階」繼續，並勾選全部權限。Workspace 信箱如果被擋下，要請管理員允許這個應用程式。

如果 Google 完全不讓未驗證的應用程式授權，請記下畫面上的訊息。這也是第 0 期的結果，因為試點會走同一條路。

滿 7 天後再執行：

```bash
go run ./gmail-check
```

兩個信箱都顯示「通過」才算完成。中途可以隨時檢查，不影響結果。期間不要更改 Google 密碼，改密碼會讓 Gmail 授權失效。也不要對同一個信箱再執行 `sign-in`，那會重新計時。

## 結束後

```bash
go run ./gmail-check remove shop@example.com
```

這會在 Google 撤銷授權，並刪除鑰匙圈裡的資料。請先對每個信箱執行 `remove`，再刪除 Google Cloud 的專案或用戶端。

## 資料放在哪裡

- 授權和用戶端密鑰放在登入鑰匙圈，項目名稱是 `aimpact-kit gmail-check`。登入這台 Mac 的使用者執行的程式都能透過 `security` 指令讀到它，所以測完要執行 `remove`。
- 信箱、時間和檢查結果記在 `~/Library/Application Support/aimpact-kit/gmail-check.json`，不含密鑰。
- 授權範圍是 `gmail.readonly` 和 `gmail.compose`。Google 的草稿權限也包含寄信，不寄信是這個程式自己的限制。
