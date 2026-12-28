INSERT INTO members (id, email, name, parent_id, manages) VALUES
  ('boss', 'boss@shop.test', '老闆', NULL, 1),
  ('ann', 'ann@shop.test', '店長安安', 'boss', 1),
  ('amy', 'amy@shop.test', '店員小美', 'ann', 0),
  ('bob', 'bob@shop.test', '店長阿博', 'boss', 1);
INSERT INTO queues (id, name) VALUES ('a', 'A 店'), ('returns', 'A 店退貨'), ('b', 'B 店'), ('office', '老闆信箱');
INSERT INTO grants (member_id, queue_id) VALUES ('ann', 'a'), ('ann', 'returns'), ('amy', 'a'), ('bob', 'b');
INSERT INTO threads (id, queue_id, subject, intent, need, mood) VALUES
  ('late', 'a', '訂單什麼時候會到？', '催單', '週五前要收到，問到貨時間', 'urgent'),
  ('bulk', 'a', '詢問杯套大量採購價格', '詢價', '想買 500 個杯套，問價格', 'calm'),
  ('legal', 'a', '關於發票與合約問題', '其他', '詢問合約條款的責任', 'calm'),
  ('care', 'a', '請問保養方式', '諮詢', '問皮件怎麼保養', 'calm'),
  ('size', 'returns', '外套尺寸不合想退貨', '退貨', '外套太小，想換大一號', 'upset'),
  ('strap', 'b', '背帶有替換的嗎', '諮詢', '想單買一條背帶', 'calm'),
  ('rent', 'office', '明年租金', '其他', '談明年的租約', 'calm');
INSERT INTO messages (id, thread_id, from_shop, from_name, from_address, reply_to, body, sent_at) VALUES
  ('late1', 'late', 0, '陳先生', 'chen@example.com', 'chen@example.com', '請問訂單大概什麼時候出貨？', unixepoch() - 180000),
  ('late2', 'late', 1, '小店客服', 'shop@example.com', 'shop@example.com', '陳先生您好，預計這兩天會出貨，出貨後會再通知您。', unixepoch() - 172800),
  ('late3', 'late', 0, '陳先生', 'chen@example.com', 'chen@example.com', '我的訂單到現在都沒有出貨通知。這是要送人的禮物，週五前一定要收到，請問來得及嗎？', unixepoch() - 2400),
  ('bulk1', 'bulk', 0, '晨光咖啡', 'order@example.com', 'order@example.com', '您好，我們是咖啡店，想採購 500 個杯套並印上 logo。請問單價、最低數量和交期？', unixepoch() - 10800),
  ('legal1', 'legal', 0, '王先生', 'wang@example.com', 'wang@example.com', '想請教貴公司合約第三條的賠償責任如何認定，以及發票抬頭能否更改。', unixepoch() - 180000),
  ('care1', 'care', 0, '張小姐', 'chang@example.com', 'chang@example.com', '收到皮夾了，很喜歡！請問平常要怎麼保養？', unixepoch() - 18000),
  ('size1', 'size', 0, '林小姐', 'lin@example.com', 'lin@example.com', '我上週買的外套收到後發現 M 號太小，肩膀很緊。吊牌還在，想換 L 號。如果沒有貨就直接退款。', unixepoch() - 93600),
  ('strap1', 'strap', 0, '李小姐', 'li@example.com', 'li@example.com', '包包很好用，請問背帶可以單買嗎？', unixepoch() - 7200),
  ('rent1', 'rent', 0, '房東', 'landlord@example.com', 'landlord@example.com', '明年的租約想跟您約時間談。', unixepoch() - 3600);
INSERT INTO gmail_drafts (message_id, text, draft_id, done_at) VALUES ('care1', '張小姐您好：平常用乾布擦拭就可以了。', 'demo', unixepoch());
INSERT INTO replies (thread_id, n, direction, draft) VALUES
  ('late', 0, '先安撫並查詢', '陳先生您好：

了解這份禮物週五前要用到。我們正在查詢您的訂單進度，請提供訂單編號，查到後會立刻回覆您。'),
  ('late', 1, '改寄急件', '陳先生您好：

我們可以為您改寄急件，請確認收件地址和電話，今天就會寄出。'),
  ('bulk', 0, '詢問細節', '您好：

謝謝您的詢問。請告訴我們杯套的尺寸、logo 的顏色數量，以及希望收到的日期。'),
  ('size', 0, '同意換貨', '林小姐您好：

很抱歉讓您久等。我們可以為您更換 L 號，請告訴我方便收件的地址和電話。'),
  ('size', 1, '同意退款', '林小姐您好：

很抱歉讓您久等。請將外套連同吊牌寄回，收到並確認後就會處理退款。'),
  ('strap', 0, '可以單買', '李小姐您好：

背帶可以單買，請告訴我們包包的型號和顏色。');
