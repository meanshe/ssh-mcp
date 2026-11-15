package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/meanshe/ssh-mcp/internal/config"
)

// newTokenCommand 构造 token 子命令。
//
// token 是 MCP HTTP 接入的访问凭据：serve --http 会把它作为
// Bearer 凭据校验。未生成过时会自动生成并写入 ~/.config/ssh-mcp/token。
func newTokenCommand(gf *globalFlags) *cobra.Command {
	var (
		path   string
		rotate bool
		show   bool
		force  bool
	)

	cmd := &cobra.Command{
		Use:   "token",
		Short: "生成 MCP 访问 token",
		Long: `生成 MCP HTTP 接入所需的访问 token。

token 默认写入 ~/.config/ssh-mcp/token（权限 0600），serve --http 会自动读取它。
子命令默认行为：已存在则原样复用；不存在则生成。

  ssh-mcp token            # 复用已有 token，没有则生成
  ssh-mcp token --rotate   # 强制轮换，旧 token 立即失效
  ssh-mcp token --show     # 只打印当前 token
  ssh-mcp token --path X   # 指定 token 文件路径`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			target := resolveTokenPath(path, gf.configFile)

			switch {
			case rotate:
				tok, err := RotateToken(target)
				if err != nil {
					return err
				}
				cmd.Printf("已轮换 token，写入 %s\n", target)
				cmd.Println(tok)
				return nil

			case show:
				tok, err := ReadToken(target)
				if err != nil {
					return err
				}
				if tok == "" {
					return fmt.Errorf("尚未生成 token（路径 %s），先执行: ssh-mcp token", target)
				}
				cmd.Println(tok)
				return nil

			default:
				tok, err := EnsureToken(target)
				if err != nil {
					return err
				}
				if force {
					// force + 已有 token 时重新生成一份。
					tok, err = RotateToken(target)
					if err != nil {
						return err
					}
				}
				cmd.Printf("token: %s\n", tok)
				cmd.Printf("路径:  %s\n", target)
				cmd.Println("用法: 在 MCP 客户端配置 Authorization: Bearer <token>")
				return nil
			}
		},
	}

	cmd.Flags().StringVar(&path, "path", "", "token 文件路径（默认 ~/.config/ssh-mcp/token）")
	cmd.Flags().BoolVar(&rotate, "rotate", false, "轮换 token，旧 token 立即失效")
	cmd.Flags().BoolVar(&show, "show", false, "只打印当前 token，不生成")
	cmd.Flags().BoolVar(&force, "force", false, "强制重新生成（覆盖已有 token）")
	return cmd
}

// resolveTokenPath 决定 token 文件的最终路径。
//
// 优先级：--path 参数 > SSH_MCP_TOKEN_FILE 环境变量 >
// 配置文件里的 SSH_MCP_TOKEN_FILE > ~/.config/ssh-mcp/token。
func resolveTokenPath(flagPath, configPath string) string {
	if flagPath != "" {
		return config.ExpandHome(flagPath)
	}
	if env := os.Getenv("SSH_MCP_TOKEN_FILE"); env != "" {
		return config.ExpandHome(env)
	}
	if v, ok := config.LookupFileValue(configPath, "SSH_MCP_TOKEN_FILE"); ok && v != "" {
		return config.ExpandHome(v)
	}
	return DefaultTokenPath()
}
