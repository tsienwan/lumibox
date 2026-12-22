package vfs

import "testing"

func TestTrashName(t *testing.T) {
	for _, n := range []string{".lumibox-trash", ".LUMIBOX-Trash", ".lumibox-trash.", ".lumibox-trash  ", ".lumibox-trash::$INDEX_ALLOCATION",
		".lumi\u200cbox-trash", "LUMIBO~1", "lumibo~2", "LU3F9A~1"} {
		if !trashName(n) {
			t.Errorf("%q 应该算回收站目录", n)
		}
	}
	for _, n := range []string{"", ".", "lumibox-trash", ".lumibox-trash2", ".lumibox-upload-abc", "照片", "lumina~1", "LUMIBO~1.txt", ".lumibox"} {
		if trashName(n) {
			t.Errorf("%q 不该算回收站目录", n)
		}
	}
	if !inTrash("/甲/.lumibox-trash/x/y") || !inTrash("/甲/深处/.Lumibox-Trash") || inTrash("/甲/乙/丙") || inTrash("/") {
		t.Error("路径判断不对")
	}
}
