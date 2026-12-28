package gmail

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"net/mail"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

// Message is a mail, or a draft of one.
type Message struct {
	ID      string
	Name    string // of the sender, or else their address
	Address string
	ReplyTo string // where an answer goes, "" when the mail names no usable address
	Subject string
	Text    string // with the names of attached files
	Sent    time.Time

	labels     []string
	redirected bool // it has a Reply-To of its own
	messageID  string
	references []string
}

func (m Message) has(label string) bool { return slices.Contains(m.labels, label) }

// Draft is whether nobody has sent it yet.
func (m Message) Draft() bool { return m.has("DRAFT") }

// Discarded is whether it is in the bin or taken for spam.
func (m Message) Discarded() bool { return m.has("TRASH") || m.has("SPAM") }

// Received is whether it arrived in the inbox.
func (m Message) Received() bool { return m.has("INBOX") && !m.FromOwner() }

// FromOwner is whether the mailbox's owner sent it. Many contact forms send
// from the shop's own address to itself, and name the customer to answer to.
func (m Message) FromOwner() bool { return m.has("SENT") && !(m.has("INBOX") && m.redirected) }

// rawMessage is a message as Gmail has it.
type rawMessage struct {
	ID, ThreadID string
	LabelIDs     []string
	InternalDate string // in milliseconds
	Payload      part
}

type part struct {
	MimeType, Filename string
	Headers            []struct{ Name, Value string }
	Body               struct{ Data string }
	Parts              []part
}

func (p part) header(name string) string {
	for _, h := range p.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

func (r rawMessage) read() Message {
	name, address := person(r.Payload.header("From"))
	customer, replyTo := person(r.Payload.header("Reply-To"))
	ms, _ := strconv.ParseInt(r.InternalDate, 10, 64)
	m := Message{ID: r.ID, Name: name, Address: address, ReplyTo: replyTo, Subject: oneLine(decodeHeader(r.Payload.header("Subject"))),
		Text: r.Payload.text(), Sent: time.UnixMilli(ms), labels: r.LabelIDs, redirected: replyTo != "" && !strings.EqualFold(replyTo, address)}
	if m.ReplyTo == "" {
		m.ReplyTo = address
	}
	if m.has("SENT") && !m.FromOwner() {
		m.Name, m.Address = customer, replyTo // who filled in the form
	}
	if ids := messageIDs.FindAllString(r.Payload.header("Message-ID"), 1); ids != nil {
		m.messageID = ids[0]
	}
	m.references = messageIDs.FindAllString(r.Payload.header("References"), -1)
	return m
}

var words = &mime.WordDecoder{CharsetReader: func(label string, input io.Reader) (io.Reader, error) { return charset.NewReaderLabel(label, input) }}

func decodeHeader(value string) string {
	if decoded, err := words.DecodeHeader(value); err == nil {
		return decoded
	}
	return value
}

func oneLine(value string) string {
	return strings.Join(strings.FieldsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

var plainAddress = regexp.MustCompile(`^[\x21-\x7e]+@[\x21-\x7e]+$`)

// person reads the first sender of a header. The address is "" when the header
// has none that a mail can be sent to.
func person(value string) (name, address string) {
	parser := mail.AddressParser{WordDecoder: words}
	list, err := parser.ParseList(value)
	if err != nil || len(list) == 0 || !plainAddress.MatchString(list[0].Address) {
		return oneLine(decodeHeader(value)), ""
	}
	address = list[0].Address
	if name = oneLine(list[0].Name); name == "" {
		name = address
	}
	return name, address
}

var messageIDs = regexp.MustCompile(`<[\x21-\x3b\x3d\x3f-\x7e]+>`)

// text is what a person reads in the mail: its plain text, or else its page.
func (p part) text() string {
	var plain, pages, files []string
	var walk func(part)
	walk = func(p part) {
		switch {
		case p.Filename != "":
			files = append(files, "📎 "+oneLine(p.Filename))
		case p.MimeType == "text/plain":
			plain = append(plain, p.content())
		case p.MimeType == "text/html":
			pages = append(pages, htmlText(p.content()))
		}
		for _, child := range p.Parts {
			walk(child)
		}
	}
	walk(p)
	text := strings.TrimSpace(strings.Join(plain, "\n"))
	if text == "" {
		text = strings.TrimSpace(strings.Join(pages, "\n"))
	}
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\x00", "")
	return strings.TrimSpace(text + "\n\n" + strings.Join(files, "\n"))
}

func (p part) content() string {
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(p.Body.Data, "="))
	if err != nil {
		return ""
	}
	// ISO-2022 passes for ASCII, but for its escapes.
	if utf8.Valid(data) && !bytes.ContainsRune(data, 0x1b) {
		return string(data)
	}
	_, params, _ := mime.ParseMediaType(p.header("Content-Type"))
	if reader, err := charset.NewReaderLabel(params["charset"], bytes.NewReader(data)); err == nil {
		if decoded, err := io.ReadAll(reader); err == nil {
			data = decoded
		}
	}
	return strings.ToValidUTF8(string(data), "\ufffd")
}

var blankLines = regexp.MustCompile(`\n[ \t]*(\n[ \t]*)+`)

// htmlText is the text of a page, with a line for each block.
func htmlText(page string) string {
	var out strings.Builder
	hidden := 0
	for tokens := html.NewTokenizer(strings.NewReader(page)); ; {
		switch kind := tokens.Next(); kind {
		case html.ErrorToken:
			return strings.TrimSpace(blankLines.ReplaceAllString(out.String(), "\n\n"))
		case html.TextToken:
			if hidden > 0 {
				continue
			}
			text := string(tokens.Text())
			if fields := strings.Fields(text); len(fields) > 0 {
				first, _ := utf8.DecodeRuneInString(text)
				last, _ := utf8.DecodeLastRuneInString(text)
				if unicode.IsSpace(first) {
					out.WriteByte(' ')
				}
				out.WriteString(strings.Join(fields, " "))
				if unicode.IsSpace(last) {
					out.WriteByte(' ')
				}
			}
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			name, _ := tokens.TagName()
			switch atom.Lookup(name) {
			case atom.Style, atom.Script, atom.Title:
				if kind == html.StartTagToken {
					hidden++
				} else if kind == html.EndTagToken && hidden > 0 {
					hidden--
				}
			case atom.Br:
				out.WriteByte('\n')
			case atom.P, atom.Div, atom.Tr, atom.Li, atom.Blockquote, atom.H1, atom.H2, atom.H3, atom.H4, atom.Table:
				if kind == html.EndTagToken {
					out.WriteByte('\n')
				}
			case atom.Td, atom.Th:
				out.WriteByte(' ')
			}
		}
	}
}

// reply writes a plain-text answer to a message, as Gmail takes it.
func reply(to Message, text string) (string, error) {
	if to.ReplyTo == "" {
		return "", errors.New("gmail: the mail has no usable address to answer to")
	}
	subject := to.Subject
	if !strings.HasPrefix(strings.ToLower(subject), "re:") {
		subject = "Re: " + subject
	}
	var out bytes.Buffer
	line := func(parts ...string) { out.WriteString(strings.Join(parts, "") + "\r\n") }
	line("To: ", to.ReplyTo)
	line("Subject: ", strings.ReplaceAll(mime.BEncoding.Encode("UTF-8", subject), "?= =?", "?=\r\n =?"))
	if to.messageID != "" {
		line("In-Reply-To: ", to.messageID)
		line("References: ", strings.Join(append(slices.Clone(to.references), to.messageID), "\r\n "))
	}
	line("MIME-Version: 1.0")
	line("Content-Type: text/plain; charset=UTF-8")
	line("Content-Transfer-Encoding: base64")
	line()
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
	encoded := base64.StdEncoding.EncodeToString([]byte(text))
	for len(encoded) > 76 {
		line(encoded[:76])
		encoded = encoded[76:]
	}
	line(encoded)
	return base64.RawURLEncoding.EncodeToString(out.Bytes()), nil
}
