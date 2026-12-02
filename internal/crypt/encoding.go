package crypt

import (
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"
)

// nameEncoding 把加密后的文件名字节编码成可以做文件名的字符串。
type nameEncoding interface {
	EncodeToString(src []byte) string
	DecodeString(s string) ([]byte, error)
}

func newNameEncoding(s string) (nameEncoding, error) {
	switch strings.ToLower(s) {
	case "", EncodingBase32:
		return base32hexLower{}, nil
	case EncodingBase64:
		return base64.RawURLEncoding, nil
	case EncodingBase32768:
		return base32768Safe, nil
	default:
		return nil, fmt.Errorf("不认识的文件名编码 %q", s)
	}
}

var errBadBase32 = errors.New("base32 文件名编码不合法")

// base32hexLower 是 rclone 用的 base32：RFC 4648 的 base32hex 字母表，转成小写、去掉填充的 "="。
// 解码时不区分大小写。
type base32hexLower struct{}

func (base32hexLower) EncodeToString(src []byte) string {
	s := base32.HexEncoding.WithPadding(base32.NoPadding).EncodeToString(src)
	return strings.ToLower(s)
}

func (base32hexLower) DecodeString(s string) ([]byte, error) {
	if strings.HasSuffix(s, "=") {
		return nil, errBadBase32
	}
	// 补回填充再解码，和 rclone 的 caseInsensitiveBase32Encoding 一致
	pad := (len(s)+7)&^7 - len(s)
	return base32.HexEncoding.DecodeString(strings.ToUpper(s) + "========"[:pad])
}

// base32768 编码，和 rclone 使用的 github.com/Max-Sum/base32768 的 SafeEncoding 完全一致。
// 字母表和算法取自该库（Copyright (c) 2019 Max Sum，MIT 许可），这里重新实现，不依赖该库。
//
// 每个字符承载 15 位；末尾不足 15 位时用一个承载 7 位的字符收尾，空位补 1。
// 字母表是 1028 个 BMP 字符，每个字符代表一个 32 字符的区块的起点：
// 排序后前 4 个区块用于 7 位的收尾字符，其余 1024 个区块用于 15 位字符。

const base32768SafeAlphabet = "ƀɀɠʀҠԀڀڠݠހ߀ကႠᄀᄠᅀᆀᇠሀሠበዠጠᎠᏀᐠᑀᑠᒀᒠᓀᓠᔀᔠᕀᕠᖀᖠᗀᗠᘀᘠᙀᚠᛀកᠠᡀᣀᦀ᧠ᨠᯀᰀᴀ⇠⋀⍀⍠⎀⎠⏀␀─┠╀╠▀■◀◠☀☠♀♠⚀⚠⛀⛠✀✠❀➀➠⠀⠠⡀⡠⢀⢠⣀⣠⤀⤠⥀⥠⦠⨠⩀⪀⪠⫠⬀⬠⭀ⰀⲀⲠⳀⴀⵀ⺠⻀㇀㐀㐠㑀㑠㒀㒠㓀㓠㔀㔠㕀㕠㖀㖠㗀㗠㘀㘠㙀㙠㚀㚠㛀㛠㜀㜠㝀㝠㞀㞠㟀㟠㠀㠠㡀㡠㢀㢠㣀㣠㤀㤠㥀㥠㦀㦠㧀㧠㨀㨠㩀㩠㪀㪠㫀㫠㬀㬠㭀㭠㮀㮠㯀㯠㰀㰠㱀㱠㲀㲠㳀㳠㴀㴠㵀㵠㶀㶠㷀㷠㸀㸠㹀㹠㺀㺠㻀㻠㼀㼠㽀㽠㾀㾠㿀㿠䀀䀠䁀䁠䂀䂠䃀䃠䄀䄠䅀䅠䆀䆠䇀䇠䈀䈠䉀䉠䊀䊠䋀䋠䌀䌠䍀䍠䎀䎠䏀䏠䐀䐠䑀䑠䒀䒠䓀䓠䔀䔠䕀䕠䖀䖠䗀䗠䘀䘠䙀䙠䚀䚠䛀䛠䜀䜠䝀䝠䞀䞠䟀䟠䠀䠠䡀䡠䢀䢠䣀䣠䤀䤠䥀䥠䦀䦠䧀䧠䨀䨠䩀䩠䪀䪠䫀䫠䬀䬠䭀䭠䮀䮠䯀䯠䰀䰠䱀䱠䲀䲠䳀䳠䴀䴠䵀䵠䶀䷀䷠一丠乀习亀亠什仠伀传佀你侀侠俀俠倀倠偀偠傀傠僀僠儀儠兀兠冀冠净几刀删剀剠劀加勀勠匀匠區占厀厠叀叠吀吠呀呠咀咠哀哠唀唠啀啠喀喠嗀嗠嘀嘠噀噠嚀嚠囀因圀圠址坠垀垠埀埠堀堠塀塠墀墠壀壠夀夠奀奠妀妠姀姠娀娠婀婠媀媠嫀嫠嬀嬠孀孠宀宠寀寠尀尠局屠岀岠峀峠崀崠嵀嵠嶀嶠巀巠帀帠幀幠庀庠廀廠开张彀彠往徠忀忠怀怠恀恠悀悠惀惠愀愠慀慠憀憠懀懠戀戠所扠技抠拀拠挀挠捀捠掀掠揀揠搀搠摀摠撀撠擀擠攀攠敀敠斀斠旀无昀映晀晠暀暠曀曠最朠杀杠枀枠柀柠栀栠桀桠梀梠检棠椀椠楀楠榀榠槀槠樀樠橀橠檀檠櫀櫠欀欠歀歠殀殠毀毠氀氠汀池沀沠泀泠洀洠浀浠涀涠淀淠渀渠湀湠満溠滀滠漀漠潀潠澀澠激濠瀀瀠灀灠炀炠烀烠焀焠煀煠熀熠燀燠爀爠牀牠犀犠狀狠猀猠獀獠玀玠珀珠琀琠瑀瑠璀璠瓀瓠甀甠畀畠疀疠痀痠瘀瘠癀癠皀皠盀盠眀眠着睠瞀瞠矀矠砀砠础硠碀碠磀磠礀礠祀祠禀禠秀秠稀稠穀穠窀窠竀章笀笠筀筠简箠節篠簀簠籀籠粀粠糀糠紀素絀絠綀綠緀締縀縠繀繠纀纠绀绠缀缠罀罠羀羠翀翠耀耠聀聠肀肠胀胠脀脠腀腠膀膠臀臠舀舠艀艠芀芠苀苠茀茠荀荠莀莠菀菠萀萠葀葠蒀蒠蓀蓠蔀蔠蕀蕠薀薠藀藠蘀蘠虀虠蚀蚠蛀蛠蜀蜠蝀蝠螀螠蟀蟠蠀蠠血衠袀袠裀裠褀褠襀襠覀覠觀觠言訠詀詠誀誠諀諠謀謠譀譠讀讠诀诠谀谠豀豠貀負賀賠贀贠赀赠趀趠跀跠踀踠蹀蹠躀躠軀軠輀輠轀轠辀辠迀迠退造遀遠邀邠郀郠鄀鄠酀酠醀醠釀釠鈀鈠鉀鉠銀銠鋀鋠錀錠鍀鍠鎀鎠鏀鏠鐀鐠鑀鑠钀钠铀铠销锠镀镠門閠闀闠阀阠陀陠隀隠雀雠需霠靀靠鞀鞠韀韠頀頠顀顠颀颠飀飠餀餠饀饠馀馠駀駠騀騠驀驠骀骠髀髠鬀鬠魀魠鮀鮠鯀鯠鰀鰠鱀鱠鲀鲠鳀鳠鴀鴠鵀鵠鶀鶠鷀鷠鸀鸠鹀鹠麀麠黀黠鼀鼠齀齠龀龠ꀀꀠꁀꁠꂀꂠꃀꃠꄀꄠꅀꅠꆀꆠꇀꇠꈀꈠꉀꉠꊀꊠꋀꋠꌀꌠꍀꍠꎀꎠꏀꏠꐀꐠꑀꑠ꒠ꔀꔠꕀꕠꖀꖠꗀꗠꙀꚠꛀ꜀꜠ꝀꞀꡀ"

const base32768BlockBit = 5

type base32768Encoding struct {
	encodeA   [1024]uint16 // 15 位字符的区块起点
	encodeB   [4]uint16    // 7 位收尾字符的区块起点
	decodeMap [2048]uint16 // 区块号（字符 >> 5）→ 数值高位；0xFFFD 表示不在字母表里
	splitter  uint16       // 小于它的字符是收尾字符
}

var base32768Safe = newBase32768(base32768SafeAlphabet)

func newBase32768(alphabet string) *base32768Encoding {
	e := new(base32768Encoding)
	encode := make([]uint16, 0, 1028)
	for _, r := range alphabet {
		if len(encode) == 1028 {
			break
		}
		if r&0xFFE0 != r {
			panic("base32768 字母表含有非区块起点的字符")
		}
		encode = append(encode, uint16(r))
	}
	if len(encode) != 1028 {
		panic("base32768 字母表必须是 1028 个字符")
	}
	slices.Sort(encode)
	e.splitter = encode[4]
	copy(e.encodeA[:], encode[4:])
	copy(e.encodeB[:], encode[:4])
	for i := range e.decodeMap {
		e.decodeMap[i] = 0xFFFD
	}
	for i, v := range e.encodeA {
		e.decodeMap[v>>base32768BlockBit] = uint16(i) << base32768BlockBit
	}
	for i, v := range e.encodeB {
		e.decodeMap[v>>base32768BlockBit] = uint16(i) << base32768BlockBit
	}
	return e
}

func (e *base32768Encoding) EncodeToString(src []byte) string {
	dst := make([]uint16, 0, (8*len(src)+14)/15)
	var left byte
	var leftn uint8
	for len(src) > 0 {
		chunk := uint16(left) << (15 - leftn)
		chunk |= uint16(src[0]) << (7 - leftn)
		if leftn < 7 && len(src) > 1 {
			chunk |= uint16(src[1]) >> (1 + leftn)
			left = src[1] & (1<<(1+leftn) - 1)
			leftn++
			src = src[2:]
		} else {
			chunk |= 1<<(7-leftn) - 1 // 空位补 1
			left, leftn = 0, 0
			src = src[1:]
		}
		chunk &= 0x7FFF
		dst = append(dst, e.encodeA[chunk>>base32768BlockBit]|chunk&(1<<base32768BlockBit-1))
	}
	if leftn > 0 {
		left = left<<(7-leftn) | (1<<(7-leftn) - 1)
		left &= 0x7F
		dst = append(dst, e.encodeB[left>>base32768BlockBit]|uint16(left&(1<<base32768BlockBit-1)))
	}
	return string(utf16.Decode(dst))
}

// base32768Error 是 base32768 解码错误，Pos 是出错字符（UTF-16 单元）的位置。
type base32768Error int

func (e base32768Error) Error() string {
	return fmt.Sprintf("base32768 文件名编码不合法（第 %d 个字符）", int(e))
}

func (e *base32768Encoding) DecodeString(s string) ([]byte, error) {
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, s)
	src := utf16.Encode([]rune(s))
	dst := make([]byte, 0, len(src)*15/8)
	var left byte
	var leftn uint8
	for i, ch := range src {
		d := e.decodeMap[ch>>base32768BlockBit]
		if d == 0xFFFD {
			return dst, base32768Error(i)
		}
		d |= ch & (1<<base32768BlockBit - 1)
		if ch < e.splitter {
			// 收尾字符：带最后不到一个字节，然后结束
			if leftn > 0 {
				dst = append(dst, left<<(8-leftn)|byte(d>>(leftn-1)))
			}
			return dst, nil
		}
		if leftn > 0 {
			dst = append(dst, left<<(8-leftn)|byte(d>>(7+leftn)), byte(d>>(leftn-1)))
			left = byte(d) & (1<<(leftn-1) - 1)
			leftn--
		} else {
			dst = append(dst, byte(d>>7))
			left = byte(d) & 0x7F
			leftn = 7
		}
	}
	return dst, nil
}
