package main

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/aimpact-client/aimpact-kit/mail"
)

// demoMail is a mailbox that keeps everything in memory.
type demoMail struct {
	mu      sync.Mutex
	threads []mail.Thread
	listed  bool
}

func (d *demoMail) List(context.Context) (mail.List, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	changed := !d.listed
	d.listed = true
	return mail.List{Threads: slices.Clone(d.threads), Changed: changed}, nil
}

func (d *demoMail) change(how func([]mail.Thread)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	how(d.threads)
	d.listed = false
}

func (d *demoMail) Thread(_ context.Context, id string) (mail.Thread, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range d.threads {
		if t.ID == id {
			t.Replies = slices.Clone(t.Replies)
			return t, nil
		}
	}
	return mail.Thread{}, mail.ErrNotFound
}

func (d *demoMail) Save(ctx context.Context, id string, reply int, text string, version int) (mail.Thread, error) {
	t, err := d.Thread(ctx, id)
	if err != nil {
		return t, err
	}
	if t.State != mail.Open || t.Replies[reply].Version != version {
		return t, &mail.Conflict{Thread: t}
	}
	t.Replies[reply].Draft = text
	t.Replies[reply].Version++
	t.Chosen = &reply
	return d.replace(t), nil
}

func (d *demoMail) replace(t mail.Thread) mail.Thread {
	d.change(func(threads []mail.Thread) {
		threads[slices.IndexFunc(threads, func(other mail.Thread) bool { return other.ID == t.ID })] = t
	})
	return t
}

func (d *demoMail) Confirm(ctx context.Context, id string, reply, version int, message string) (mail.Thread, error) {
	t, err := d.Thread(ctx, id)
	if err != nil {
		return t, err
	}
	if t.State != mail.Open || t.Replies[reply].Version != version || t.Asks() != message {
		return t, &mail.Conflict{Thread: t}
	}
	t.State = mail.Queued
	return d.replace(t), nil
}

func (d *demoMail) Close(ctx context.Context, id string, closed bool, message string) (mail.Thread, error) {
	t, err := d.Thread(ctx, id)
	if err != nil {
		return t, err
	}
	if t.State == mail.Queued || t.Asks() != message {
		return t, &mail.Conflict{Thread: t}
	}
	t.State = mail.Open
	if closed {
		t.State = mail.Closed
	}
	return d.replace(t), nil
}

// newDemoMail returns made-up mail for --demo and the tests.
func newDemoMail(now time.Time) *demoMail {
	d := &demoMail{threads: []mail.Thread{
		{ID: "size", From: "林小姐", ReplyTo: "lin@example.com", Subject: "外套尺寸不合想退貨", Intent: "退貨", Need: "外套太小，想換大一號", Mood: mail.Upset, State: mail.Open,
			Received: now.Add(-26 * time.Hour).Unix(),
			Messages: []mail.Message{
				{From: "林小姐", Sent: now.Add(-75 * time.Hour).Unix(), Body: "請問外套可以換尺寸嗎？"},
				{From: "小店客服", FromShop: true, Sent: now.Add(-74 * time.Hour).Unix(), Body: "林小姐您好，七天內吊牌完整都可以更換，請告訴我們想換的尺寸。"},
				{From: "林小姐", Sent: now.Add(-26 * time.Hour).Unix(), Body: "我上週買的外套收到後發現 M 號太小，肩膀很緊。吊牌還在，想換 L 號。如果沒有貨就直接退款。"},
				{From: "林小姐", Sent: now.Add(-2 * time.Hour).Unix(), Body: "昨天寫的信還沒有人回，麻煩盡快處理。"},
			},
			Replies: []mail.Reply{
				{Direction: "同意換貨", Draft: "林小姐您好：\n\n很抱歉讓您久等，也謝謝您保留吊牌。我們可以為您更換 L 號，請告訴我方便收件的地址和電話，我們會安排換貨。\n\n如果 L 號沒有庫存，我們會再與您確認退款。"},
				{Direction: "同意退款", Draft: "林小姐您好：\n\n很抱歉讓您久等。我們可以為您辦理退貨退款，請將外套連同吊牌寄回，收到並確認後就會處理退款。"},
				{Direction: "先詢問", Draft: "林小姐您好：\n\n很抱歉讓您久等。為了盡快協助您，請提供訂單編號，並拍一張吊牌的照片給我們，謝謝。"},
			}},
		{ID: "bulk", From: "晨光咖啡", ReplyTo: "order@example.com", Subject: "詢問杯套大量採購價格", Intent: "詢價", Need: "想買 500 個杯套，問價格", Mood: mail.Calm, State: mail.Open,
			Received: now.Add(-3 * time.Hour).Unix(),
			Messages: []mail.Message{
				{From: "晨光咖啡", Sent: now.Add(-3 * time.Hour).Unix(), Body: "您好，我們是咖啡店，想採購 500 個杯套並印上 logo。請問單價、最低數量和交期？"},
			},
			Replies: []mail.Reply{
				{Direction: "詢問細節", Draft: "您好：\n\n謝謝您的詢問。為了提供準確的報價，請告訴我們杯套的尺寸、logo 的顏色數量，以及希望收到的日期。"},
				{Direction: "約時間通話", Draft: "您好：\n\n謝謝您的詢問。大量採購可以依需求調整，方便的話請告訴我們聯絡電話和合適的時間，我們會與您通話說明。"},
			}},
		{ID: "late", From: "陳先生", ReplyTo: "chen@example.com", Subject: "訂單什麼時候會到？", Intent: "催單", Need: "週五前要收到，問到貨時間", Mood: mail.Urgent, State: mail.Open,
			Received: now.Add(-40 * time.Minute).Unix(),
			Messages: []mail.Message{
				{From: "陳先生", Sent: now.Add(-40 * time.Minute).Unix(), Body: "我的訂單到現在都沒有出貨通知。這是要送人的禮物，週五前一定要收到，請問來得及嗎？"},
			},
			Replies: []mail.Reply{
				{Direction: "先安撫並查詢", Draft: "陳先生您好：\n\n了解這份禮物週五前要用到。我們正在查詢您的訂單進度，請提供訂單編號，查到後會立刻回覆您。"},
			}},
		{ID: "legal", From: "王先生", ReplyTo: "wang@example.com", Subject: "關於發票與合約問題", Intent: "其他", Need: "詢問合約條款的責任", Mood: mail.Calm, State: mail.Open,
			Received: now.Add(-50 * time.Hour).Unix(),
			Messages: []mail.Message{
				{From: "王先生", Sent: now.Add(-50 * time.Hour).Unix(), Body: "想請教貴公司合約第三條的賠償責任如何認定，以及發票抬頭能否更改。"},
			}},
		{ID: "thanks", From: "張小姐", ReplyTo: "chang@example.com", Subject: "請問保養方式", Intent: "諮詢", Need: "問皮件怎麼保養", Mood: mail.Calm, State: mail.Drafted,
			Received: now.Add(-5 * time.Hour).Unix(),
			Messages: []mail.Message{
				{From: "張小姐", Sent: now.Add(-5 * time.Hour).Unix(), Body: "收到皮夾了，很喜歡！請問平常要怎麼保養？"},
			}},
	}}
	for _, t := range d.threads {
		for i := range t.Messages {
			t.Messages[i].ID = t.ID + strconv.Itoa(i)
		}
	}
	return d
}
