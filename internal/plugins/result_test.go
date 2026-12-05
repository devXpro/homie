package plugins

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestToResultKeepsImages(t *testing.T) {
	res, err := toResult(&mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: "Screen of the TV."},
		&mcp.ImageContent{MIMEType: "image/jpeg", Data: []byte("\xff\xd8")},
		&mcp.ImageContent{MIMEType: "text/plain", Data: []byte("x")}, // not an image: dropped
		&mcp.ImageContent{MIMEType: "image/png"},                     // no bytes: dropped
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Screen of the TV." || len(res.Images) != 1 {
		t.Fatalf("%+v", res)
	}
	if img := res.Images[0]; img.MIMEType != "image/jpeg" || string(img.Data) != "\xff\xd8" {
		t.Fatalf("image %+v", img)
	}
}
