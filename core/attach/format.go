package attach

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gotd/td/tg"

	"github.com/GramCrewHQ/telegram-mcp/core/safety"
)

// Kinds of attachments.
const (
	KindPhoto     = "photo"
	KindVoice     = "voice"
	KindFile      = "file"
	KindVideo     = "video"
	KindVideoNote = "video_message"
	KindAudio     = "audio" // music
	KindGIF       = "gif"
	KindSticker   = "sticker"
)

// Info is what a list of messages says about an attachment.
type Info struct {
	Kind string `json:"kind"`
	// Name was written by the sender. Show what FilterName returns instead.
	Name    string `json:"name,omitempty"`
	MIME    string `json:"mime,omitempty"` // one of ours, or "": the sender's app can write anything there
	Size    int64  `json:"size,omitempty"` // bytes; for a photo those of the size that Read picks
	Seconds int    `json:"seconds,omitempty"`
}

const maxName = 255

// FilterName returns the name as an AI may see it. It is cut after the filters:
// they wouldn't recognise half a secret.
func (i Info) FilterName(f safety.Filters) safety.Filtered {
	name := f.Apply(i.Name)
	if r := []rune(name.Text); len(r) > maxName {
		name.Text = string(r[:maxName])
	}
	return name
}

// Attributes renders the info for a message tag. name is the escaped name.
func (i Info) Attributes(name string) string {
	return fmt.Sprintf(`attachment="%s"`, i.Kind) + i.details("attachment_", name)
}

// attributes is the same for the head of a file that was read.
func (i Info) attributes(name string) string {
	return fmt.Sprintf(`kind="%s"`, i.Kind) + i.details("", name)
}

func (i Info) details(prefix, name string) string {
	var b strings.Builder
	if name != "" {
		fmt.Fprintf(&b, ` %sname="%s"`, prefix, name)
	}
	if i.MIME != "" {
		fmt.Fprintf(&b, ` %stype="%s"`, prefix, i.MIME)
	}
	if i.Size > 0 {
		fmt.Fprintf(&b, ` %ssize="%d"`, prefix, i.Size)
	}
	if i.Seconds > 0 {
		fmt.Fprintf(&b, ` %sseconds="%d"`, prefix, i.Seconds)
	}
	return b.String()
}

// Describe returns what to say about the attachment of a message, nil if it has
// none. It needs no request.
func Describe(m *tg.Message) *Info {
	f, ok := locate(m.Media, DefaultLimits().Photo)
	if !ok {
		return nil
	}
	return &f.info
}

// located is a file and where Telegram keeps it.
type located struct {
	info     Info
	location tg.InputFileLocationClass // nil: a photo without a size that fits
	dc       int
	expires  bool // view-once or self-destructing
}

func locate(media tg.MessageMediaClass, photoLimit int64) (located, bool) {
	switch v := media.(type) {
	case *tg.MessageMediaPhoto:
		p, ok := v.Photo.(*tg.Photo)
		if !ok {
			return located{}, false
		}
		f := located{info: Info{Kind: KindPhoto, MIME: "image/jpeg"}, dc: p.DCID, expires: v.TTLSeconds != 0}
		if s, ok := pick(p.Sizes, photoLimit); ok {
			f.info.Size = s.size
			f.location = &tg.InputPhotoFileLocation{ID: p.ID, AccessHash: p.AccessHash, FileReference: p.FileReference, ThumbSize: s.name}
		}
		return f, true
	case *tg.MessageMediaDocument:
		d, ok := v.Document.(*tg.Document)
		if !ok {
			return located{}, false
		}
		return located{
			info:     describe(d),
			location: &tg.InputDocumentFileLocation{ID: d.ID, AccessHash: d.AccessHash, FileReference: d.FileReference},
			dc:       d.DCID, expires: v.TTLSeconds != 0,
		}, true
	}
	return located{}, false
}

func describe(d *tg.Document) Info {
	i, rank := Info{Kind: KindFile, Size: d.Size}, 0
	better := func(kind string, r int) { // a sticker or a GIF can be a video as well
		if r > rank {
			i.Kind, rank = kind, r
		}
	}
	if mime := strings.ToLower(d.MimeType); formats[mime] != (format{}) || mime == voiceFile.mime {
		i.MIME = mime
	}
	for _, a := range d.Attributes {
		switch a := a.(type) {
		case *tg.DocumentAttributeFilename:
			i.Name = a.FileName
		case *tg.DocumentAttributeSticker, *tg.DocumentAttributeCustomEmoji:
			better(KindSticker, 3)
		case *tg.DocumentAttributeAnimated:
			better(KindGIF, 2)
		case *tg.DocumentAttributeVideo:
			if a.RoundMessage {
				better(KindVideoNote, 1)
			} else {
				better(KindVideo, 1)
			}
		case *tg.DocumentAttributeAudio:
			if a.Voice {
				better(KindVoice, 1)
				i.Seconds = a.Duration
			} else {
				better(KindAudio, 1)
			}
		}
	}
	return i
}

type photoSize struct {
	name string
	size int64
	area int
}

// maxPhotoSide: AI models scale larger pictures down anyway.
const maxPhotoSide = 1280

// pick returns the largest size that fits the limits.
func pick(sizes []tg.PhotoSizeClass, limit int64) (best photoSize, ok bool) {
	for _, sc := range sizes {
		var s photoSize
		var w, h int
		switch v := sc.(type) {
		case *tg.PhotoSize:
			w, h, s = v.W, v.H, photoSize{name: v.Type, size: int64(v.Size)}
		case *tg.PhotoSizeProgressive:
			if len(v.Sizes) == 0 {
				continue
			}
			w, h, s = v.W, v.H, photoSize{name: v.Type, size: int64(v.Sizes[len(v.Sizes)-1])}
		default: // tiny previews
			continue
		}
		s.area = w * h
		if max(w, h) <= maxPhotoSide && s.size <= limit && (!ok || s.area > best.area) {
			best, ok = s, true
		}
	}
	return best, ok
}

// format is a type of file that can be read, and the block it is returned in.
type format struct{ block, ext, mime, dir string }

const office = "application/vnd.openxmlformats-officedocument."

var (
	imageFile = format{block: "image"}
	voiceFile = format{"audio", ".ogg", "audio/ogg", ""}
	pdfFile   = format{"resource", ".pdf", "application/pdf", ""}
	docxFile  = format{"resource", ".docx", office + "wordprocessingml.document", "word/"}
	xlsxFile  = format{"resource", ".xlsx", office + "spreadsheetml.sheet", "xl/"}
	pptxFile  = format{"resource", ".pptx", office + "presentationml.presentation", "ppt/"}
	textFile  = format{"text", ".txt", "text/plain", ""}
)

// formats by extension and by MIME type.
var formats = map[string]format{
	".jpg": imageFile, ".jpeg": imageFile, ".png": imageFile, ".webp": imageFile,
	"image/jpeg": imageFile, "image/png": imageFile, "image/webp": imageFile,
	".pdf": pdfFile, pdfFile.mime: pdfFile,
	".docx": docxFile, docxFile.mime: docxFile, ".xlsx": xlsxFile, xlsxFile.mime: xlsxFile, ".pptx": pptxFile, pptxFile.mime: pptxFile,
	".txt": textFile, ".md": textFile, ".markdown": textFile, ".csv": textFile, ".tsv": textFile, ".json": textFile, ".log": textFile,
	"text/plain": textFile, "text/markdown": textFile, "text/csv": textFile, "application/json": textFile,
}

// format is what the file claims to be. A sender's app often gives no useful
// MIME type, so the name comes first.
func (f located) format() (format, bool) {
	switch f.info.Kind {
	case KindPhoto:
		return imageFile, true
	case KindVoice:
		return voiceFile, true
	case KindFile:
		if k, ok := formats[strings.ToLower(path.Ext(f.info.Name))]; ok {
			return k, true
		}
		k, ok := formats[f.info.MIME]
		return k, ok
	}
	return format{}, false
}

// check compares the claim with the first bytes, or with the list of parts of an
// Office file, and returns the real MIME type.
func (k format) check(data []byte) (mime string, ok bool) {
	real := http.DetectContentType(data)
	switch k {
	case imageFile:
		return real, formats[real] == imageFile
	case voiceFile:
		return k.mime, real == "application/ogg"
	case pdfFile: // some programs write a byte order mark or an empty line first
		return k.mime, bytes.HasPrefix(bytes.TrimLeft(data[:min(len(data), 1024)], "\ufeff\r\n\t \x00"), []byte("%PDF-"))
	case textFile:
		return k.mime, utf8.Valid(data) && !bytes.Contains(data, []byte{0})
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data))) // reads the list only, nothing is unpacked
	return k.mime, err == nil && slices.ContainsFunc(z.File, func(f *zip.File) bool { return f.Name == "[Content_Types].xml" }) &&
		slices.ContainsFunc(z.File, func(f *zip.File) bool { return strings.HasPrefix(f.Name, k.dir) })
}
