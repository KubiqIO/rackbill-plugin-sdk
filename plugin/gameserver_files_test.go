package plugin

import (
	"bytes"
	"context"
	"reflect"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type gameFilesPanel struct {
	gameTestPanel
	directory string
	entries   []GameFile
	contents  map[string][]byte
	action    GameFileAction
	reply     GameFileActionResult
	listErr   error
	actionErr error
}

func (p *gameFilesPanel) GameFiles(_ context.Context, ref GameRef, directory string) ([]GameFile, error) {
	p.checkRef(ref)
	p.directory = directory
	return p.entries, p.listErr
}

func (p *gameFilesPanel) GameFileRead(_ context.Context, ref GameRef, path string) ([]byte, error) {
	p.checkRef(ref)
	data, ok := p.contents[path]
	if !ok {
		return nil, Refused("The save file no longer exists.")
	}
	return data, nil
}

func (p *gameFilesPanel) GameFileWrite(_ context.Context, ref GameRef, path string, data []byte) error {
	p.checkRef(ref)
	if p.actionErr != nil {
		return p.actionErr
	}
	p.contents[path] = data
	return nil
}

func (p *gameFilesPanel) GameFileAction(_ context.Context, ref GameRef, in GameFileAction) (GameFileActionResult, error) {
	p.checkRef(ref)
	p.action = in
	return p.reply, p.actionErr
}

func TestGameFileInventoryAndContentRoundTrip(t *testing.T) {
	const directory = "/saves/世界 2"
	const path = directory + "/player.dat"
	original := []byte{0x00, 0x9f, 0xff, 0x0a}
	panel := &gameFilesPanel{
		gameTestPanel: gameTestPanel{t: t},
		entries: []GameFile{
			{Name: "player.dat", Size: int64(len(original)), IsFile: true, Mode: "-rw-r--r--", ModeBits: "644", MimeType: "application/octet-stream",
				CreatedUnix: 2_220_000_000, ModifiedUnix: 2_220_000_017},
			{Name: "archive.tar", Size: 9 << 30, IsFile: true, Mode: "-r--r-----", ModeBits: "440", MimeType: "application/x-tar"},
			{Name: "latest", IsSymlink: true, Mode: "lrwxrwxrwx", ModeBits: "777"},
		},
		contents: map[string][]byte{path: original},
	}
	client := ProvisionerClient(dialProvisionerRPC(t, panel)).(GameServerManager)
	ctx, ref := t.Context(), gameTestRef()
	files, err := client.GameFiles(ctx, ref, directory)
	if err != nil || panel.directory != directory || !reflect.DeepEqual(files, panel.entries) {
		t.Fatalf("listing %q returned %+v, err %v", panel.directory, files, err)
	}
	got, err := client.GameFileRead(ctx, ref, path)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("saved game read = %x, err %v", got, err)
	}
	updated := []byte{0xd0, 0x00, 0x0d, 0x0a, 0xfe}
	if err := client.GameFileWrite(ctx, ref, path, updated); err != nil || !bytes.Equal(panel.contents[path], updated) {
		t.Fatalf("saved game write = %x, err %v", panel.contents[path], err)
	}
	panel.actionErr = Refused("The server has reached its disk quota.")
	err = client.GameFileWrite(ctx, ref, path, original)
	if reason, refused := IsRefused(err); !refused || reason != "The server has reached its disk quota." {
		t.Fatalf("disk quota refusal returned %v", err)
	}
	_, err = client.GameFileRead(ctx, ref, directory+"/removed.dat")
	if reason, refused := IsRefused(err); !refused || reason != "The save file no longer exists." {
		t.Fatalf("missing file returned %v", err)
	}
	panel.listErr = status.Error(codes.Unavailable, "storage is offline")
	files, err = client.GameFiles(ctx, ref, directory)
	if _, refused := IsRefused(err); refused || status.Code(err) != codes.Unavailable || len(files) != 0 {
		t.Fatalf("unavailable listing returned %+v, err %v", files, err)
	}
}

func TestGameFileActionsRoundTrip(t *testing.T) {
	panel := &gameFilesPanel{gameTestPanel: gameTestPanel{t: t}}
	client := ProvisionerClient(dialProvisionerRPC(t, panel)).(GameServerManager)
	archive := GameFile{Name: "worlds.tar.gz", IsFile: true, Size: 5 << 30, ModeBits: "640", ModifiedUnix: 2_220_000_017}
	for _, tc := range []struct {
		request GameFileAction
		reply   GameFileActionResult
	}{
		{GameFileAction{Action: GameFileRename, Root: "/saves", Renames: []GameRename{
			{From: "春.dat", To: "spring.dat"}, {From: "秋.dat", To: "autumn.dat"},
		}}, GameFileActionResult{}},
		{GameFileAction{Action: GameFileCompress, Root: "/saves", Files: []string{"spring.dat", "autumn.dat"}}, GameFileActionResult{File: &archive}},
		{GameFileAction{Action: GameFileDownload, Files: []string{"/saves/" + archive.Name}}, GameFileActionResult{URL: "https://files.example.test/download/42"}},
		{GameFileAction{Action: GameFilePull, Root: "/maps", Name: "arena.zip", URL: "https://maps.example.test/arena.zip"}, GameFileActionResult{}},
		{GameFileAction{Action: GameFileChmod, Root: "/saves", Files: []string{"spring.dat"}, Mode: "0640"}, GameFileActionResult{}},
	} {
		t.Run(tc.request.Action, func(t *testing.T) {
			panel.reply = tc.reply
			got, err := client.GameFileAction(t.Context(), gameTestRef(), tc.request)
			if err != nil || !reflect.DeepEqual(got, tc.reply) {
				t.Fatalf("action result = %+v, want %+v, err %v", got, tc.reply, err)
			}
			in, want := panel.action, tc.request
			if in.Action != want.Action || in.Root != want.Root || in.Name != want.Name || in.Mode != want.Mode || in.URL != want.URL ||
				!slices.Equal(in.Files, want.Files) || !slices.Equal(in.Renames, want.Renames) {
				t.Fatalf("panel received %+v, want %+v", in, want)
			}
		})
	}
	const reason = "Downloads are disabled during transfer."
	panel.actionErr = Refused(reason)
	panel.reply = GameFileActionResult{URL: "https://files.example.test/download/42"}
	got, err := client.GameFileAction(t.Context(), gameTestRef(), GameFileAction{Action: GameFileDownload, Files: []string{"/saves/worlds.tar.gz"}})
	if message, refused := IsRefused(err); !refused || message != reason || got != (GameFileActionResult{}) {
		t.Fatalf("refused download returned %+v, err %v", got, err)
	}
}
