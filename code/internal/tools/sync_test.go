package tools

import "testing"

// 回归：绝对路径同步时，远端 cat 必须拿到带开头 '/' 的原始路径。
// 历史缺陷：normalizeRel 剥掉开头 '/' 后误用 relPath 作下载路径，
// 远端 cat "tmp/..." 相对会话 cwd 失败，报"没有那个文件或目录"，
// 表现是 ssh_sync 稳定返回 SYNC_FAILED（1 个文件失败）却看不到细节。
func TestRemotePathForManifestAbsolute(t *testing.T) {
	cases := []struct {
		name       string
		item       remoteFile
		remoteRoot string
		want       string
	}{
		{
			name: "absolute path keeps leading slash",
			item: remoteFile{
				relPath:    "tmp/ssh-mcp-copy-verify/src/note.txt",
				remotePath: "/tmp/ssh-mcp-copy-verify/src/note.txt",
				absolute:   true,
			},
			remoteRoot: "/home/pi",
			want:       "/tmp/ssh-mcp-copy-verify/src/note.txt",
		},
		{
			name: "absolute path under cwd still uses original",
			item: remoteFile{
				relPath:    "home/pi/app/config.yaml",
				remotePath: "/home/pi/app/config.yaml",
				absolute:   true,
			},
			remoteRoot: "/tmp",
			want:       "/home/pi/app/config.yaml",
		},
		{
			name: "relative path joins cwd",
			item: remoteFile{
				relPath:    "logs/app.log",
				remotePath: "./logs/app.log",
				absolute:   false,
			},
			remoteRoot: "/home/pi",
			want:       "/home/pi/logs/app.log",
		},
		{
			name: "relative path with cwd tilde",
			item: remoteFile{
				relPath:    "a.txt",
				remotePath: "a.txt",
				absolute:   false,
			},
			remoteRoot: "~",
			want:       "a.txt",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := remotePathForManifest(c.item, c.remoteRoot)
			if got != c.want {
				t.Errorf("remotePathForManifest() = %q, want %q", got, c.want)
			}
		})
	}
}
