// Command relsign 是发布签名工具：生成发布密钥对，给发布页上的可执行文件签名。
//
//	go run ./tools/relsign gen                 生成密钥对：公钥用 -X main.updateKey=… 编译进程序，私钥种子只放在发布流程的机密里
//	go run ./tools/relsign sign <文件>...      用环境变量 LUMIBOX_RELEASE_KEY（base64 的私钥种子）签名，写出 <文件>.sig
//	go run ./tools/relsign verify <公钥> <文件>  用公钥检查 <文件>.sig
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/tsienwan/lumibox/internal/update"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "relsign:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("用法：relsign gen | sign <文件>... | verify <公钥> <文件>")
	}
	switch args[0] {
	case "gen":
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		fmt.Println("公钥（编译进程序）：", base64.StdEncoding.EncodeToString(pub))
		fmt.Println("私钥种子（只放进发布流程的机密）：", base64.StdEncoding.EncodeToString(priv.Seed()))
		return nil
	case "sign":
		seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(os.Getenv("LUMIBOX_RELEASE_KEY")))
		if err != nil || len(seed) != ed25519.SeedSize {
			return errors.New("环境变量 LUMIBOX_RELEASE_KEY 里没有合法的私钥种子")
		}
		priv := ed25519.NewKeyFromSeed(seed)
		for _, f := range args[1:] {
			b, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			if err := os.WriteFile(f+".sig", []byte(update.Sign(priv, b)+"\n"), 0o644); err != nil {
				return err
			}
			fmt.Println("已签名", f)
		}
		return nil
	case "verify":
		if len(args) != 3 {
			return errors.New("用法：relsign verify <公钥> <文件>")
		}
		key, err := update.ParseKey(args[1])
		if err != nil {
			return err
		}
		b, err := os.ReadFile(args[2])
		if err != nil {
			return err
		}
		sig, err := os.ReadFile(args[2] + ".sig")
		if err != nil {
			return err
		}
		if err := update.Verify(key, b, sig); err != nil {
			return err
		}
		fmt.Println("签名正确")
		return nil
	}
	return fmt.Errorf("不认识的子命令：%s", args[0])
}
