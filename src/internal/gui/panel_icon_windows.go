package gui

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"txp/internal/model"
)

const (
	panelIconBytes = 4 << 20
	panelIconSide  = 2048
	panelIconSize  = 32
)

var (
	panelIconRoot     string
	panelDrawIcon     = user32.NewProc("DrawIconEx")
	panelDestroyIcon  = user32.NewProc("DestroyIcon")
	panelCreateIcon   = user32.NewProc("CreateIconIndirect")
	panelCreateDIB    = gdi32.NewProc("CreateDIBSection")
	panelCreateBitmap = gdi32.NewProc("CreateBitmap")
	panelDeleteObject = gdi32.NewProc("DeleteObject")
	panelDialogs      = syscall.NewLazyDLL("comdlg32.dll")
	panelOpenFile     = panelDialogs.NewProc("GetOpenFileNameW")
	panelDialogError  = panelDialogs.NewProc("CommDlgExtendedError")
)

type panelBitmapInfo struct {
	size        uint32
	width       int32
	height      int32
	planes      uint16
	bitCount    uint16
	compression uint32
	imageSize   uint32
	xppm, yppm  int32
	used, limit uint32
}

type panelIconInfo struct {
	isIcon             int32
	xHotspot, yHotspot uint32
	mask, color        uintptr
}

type panelFileDialog struct {
	size                    uint32
	owner, instance         uintptr
	filter, customFilter    *uint16
	customSize, filterIndex uint32
	file                    *uint16
	fileSize                uint32
	fileTitle               *uint16
	fileTitleSize           uint32
	initialDirectory, title *uint16
	flags                   uint32
	fileOffset, extension   uint16
	defaultExtension        *uint16
	param, hook             uintptr
	template                *uint16
	reserved                uintptr
	reservedInt, flagsEx    uint32
}

// ConfigurePanelIcons sets the base for library-relative icon paths.
func ConfigurePanelIcons(root string) {
	panelIconRoot = root
}

func panelIconPath(value string) (string, error) {
	if !model.IsSafeLocalPath(value) {
		return "", errors.New("укажите путь к локальному изображению")
	}
	path := filepath.Clean(filepath.FromSlash(value))
	if !filepath.IsAbs(path) {
		if filepath.VolumeName(path) != "" || strings.HasPrefix(path, "\\") {
			return "", errors.New("укажите полный путь или путь относительно папки TXP")
		}
		root := panelIconRoot
		if root == "" {
			exe, err := os.Executable()
			if err != nil {
				return "", err
			}
			root = filepath.Dir(exe)
		}
		path = filepath.Join(root, path)
	}
	if strings.HasPrefix(path, "\\\\") || strings.Contains(strings.TrimPrefix(path, filepath.VolumeName(path)), ":") {
		return "", errors.New("укажите путь к локальному изображению")
	}
	return path, nil
}

func loadPanelIcon(value string) (uintptr, error) {
	path, err := panelIconPath(value)
	if err != nil {
		return 0, err
	}
	stat, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	if !stat.Mode().IsRegular() || stat.Size() > panelIconBytes {
		return 0, errors.New("выберите файл изображения размером до 4 МБ")
	}
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, panelIconBytes+1))
	if err != nil {
		return 0, err
	}
	if len(data) > panelIconBytes {
		return 0, errors.New("выберите файл изображения размером до 4 МБ")
	}
	img, err := decodePanelIcon(data)
	if err != nil {
		return 0, err
	}
	return makePanelIcon(img)
}

func decodePanelIcon(data []byte) (image.Image, error) {
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("выберите изображение PNG, JPEG или GIF")
	}
	if config.Width < 1 || config.Height < 1 || config.Width > panelIconSide || config.Height > panelIconSide {
		return nil, errors.New("размер изображения должен быть не больше 2048×2048")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("повреждённое изображение: %w", err)
	}
	return img, nil
}

func makePanelIcon(img image.Image) (uintptr, error) {
	info := panelBitmapInfo{
		size: uint32(unsafe.Sizeof(panelBitmapInfo{})), width: panelIconSize, height: -panelIconSize,
		planes: 1, bitCount: 32, imageSize: panelIconSize * panelIconSize * 4,
	}
	var pixels *uint32
	color, _, err := panelCreateDIB.Call(0, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&pixels)), 0, 0)
	if color == 0 {
		return 0, err
	}
	defer panelDeleteObject.Call(color)
	writePanelIconPixels(unsafe.Slice(pixels, panelIconSize*panelIconSize), img)

	var maskBits [panelIconSize * panelIconSize / 8]byte
	mask, _, err := panelCreateBitmap.Call(panelIconSize, panelIconSize, 1, 1, uintptr(unsafe.Pointer(&maskBits[0])))
	if mask == 0 {
		return 0, err
	}
	defer panelDeleteObject.Call(mask)
	iconInfo := panelIconInfo{isIcon: 1, mask: mask, color: color}
	handle, _, err := panelCreateIcon.Call(uintptr(unsafe.Pointer(&iconInfo)))
	if handle == 0 {
		return 0, err
	}
	return handle, nil
}

func writePanelIconPixels(pixels []uint32, img image.Image) {
	clear(pixels)
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	longest := max(w, h)
	width, height := max(1, w*panelIconSize/longest), max(1, h*panelIconSize/longest)
	left, top := (panelIconSize-width)/2, (panelIconSize-height)/2
	for y := range height {
		for x := range width {
			sx, sy := bounds.Min.X+(2*x+1)*w/(2*width), bounds.Min.Y+(2*y+1)*h/(2*height)
			r, g, b, a := img.At(sx, sy).RGBA()
			pixels[(top+y)*panelIconSize+left+x] = (a>>8)<<24 | (r>>8)<<16 | (g>>8)<<8 | b>>8
		}
	}
}

func choosePanelIcon(owner syscall.Handle) (string, error) {
	buffer := make([]uint16, 32768)
	filter := utf16.Encode([]rune("Изображения PNG, JPEG, GIF\x00*.png;*.jpg;*.jpeg;*.gif\x00\x00"))
	dialog := panelFileDialog{
		owner: uintptr(owner), filter: &filter[0], filterIndex: 1, file: &buffer[0],
		fileSize: uint32(len(buffer)), title: panelUTF16("Выберите иконку ячейки"),
		flags: 0x00000800 | 0x00001000 | 0x00000008 | 0x00080000, // PATHMUSTEXIST | FILEMUSTEXIST | NOCHANGEDIR | EXPLORER
	}
	dialog.size = uint32(unsafe.Sizeof(dialog))
	accepted, _, _ := panelOpenFile.Call(uintptr(unsafe.Pointer(&dialog)))
	if accepted == 0 {
		if code, _, _ := panelDialogError.Call(); code != 0 {
			return "", fmt.Errorf("не удалось открыть выбор иконки (код %d)", code)
		}
		return "", nil
	}
	path := syscall.UTF16ToString(buffer)
	handle, err := loadPanelIcon(path)
	if err != nil {
		return "", fmt.Errorf("иконка: %w", err)
	}
	panelDestroyIcon.Call(handle)
	if panelIconRoot != "" {
		if rel, err := filepath.Rel(panelIconRoot, path); err == nil && filepath.IsLocal(rel) {
			return filepath.ToSlash(rel), nil
		}
	}
	return path, nil
}
