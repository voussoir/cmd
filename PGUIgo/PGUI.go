package main

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"io/fs"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"gioui.org/app"
	"gioui.org/font"
	"gioui.org/font/gofont"
	"gioui.org/font/opentype"
	"gioui.org/io/key"
	"gioui.org/io/system"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"golang.org/x/sys/windows"
)

const (
	top_margin_dp      = 8
	top_side_margin_dp = 8
	top_bar_height_dp  = 30
	top_gap_dp         = 8
	grid_margin_dp     = 1
	cell_gap_dp        = 2
	cell_width_dp      = 94
	cell_height_dp     = 41
	folder_side_dp     = 26
	folder_gap_dp      = 4
	min_width_dp       = 166
	entry_text_size    = 12
	button_text_size   = 12
)

var (
	color_background       = color.NRGBA{R: 0x00, G: 0x00, B: 0x00, A: 0xff}
	color_text             = color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
	color_text_disabled    = color.NRGBA{R: 0x55, G: 0x55, B: 0x55, A: 0xff}
	color_entry_background = color.NRGBA{R: 0x22, G: 0x22, B: 0x22, A: 0xff}
	color_highlight        = color.NRGBA{R: 0x00, G: 0xaa, B: 0x00, A: 0xff}
	color_selection        = color.NRGBA{R: 0x00, G: 0xaa, B: 0x00, A: 0x60}
	color_border           = color.NRGBA{R: 0x33, G: 0x33, B: 0x33, A: 0xff}
	color_border_disabled  = color.NRGBA{R: 0x1a, G: 0x1a, B: 0x1a, A: 0xff}
	color_border_hover     = color.NRGBA{R: 0x55, G: 0x55, B: 0x55, A: 0xff}
	color_hover            = color.NRGBA{R: 0x10, G: 0x10, B: 0x10, A: 0xff}
	color_pressed          = color.NRGBA{R: 0x1e, G: 0x1e, B: 0x1e, A: 0xff}
)

type shortcut struct {
	path        string
	name        string
	search_name string
}

type program_button struct {
	shortcut  shortcut
	clickable widget.Clickable
}

type launcher struct {
	window      *app.Window
	shaper      *text.Shaper
	face        font.Typeface
	editor      widget.Editor
	open_button widget.Clickable

	folder      string
	buttons     []*program_button
	matches     []bool
	filter_text string
	ready       int

	focus_requested bool
}

func main() {
	log.SetFlags(0)

	folder := find_shortcut_folder()
	shortcuts, err := find_shortcuts(folder)
	if err != nil {
		log.Printf("Reading %s: %v", folder, err)
	}

	gui := new_launcher(folder, shortcuts)
	gui.run()
}

func new_launcher(folder string, shortcuts []shortcut) *launcher {
	faces, face := load_ui_font()
	gui := &launcher{
		folder:  folder,
		shaper:  text.NewShaper(text.WithCollection(faces)),
		face:    face,
		buttons: make([]*program_button, 0, len(shortcuts)),
		matches: make([]bool, len(shortcuts)),
		ready:   -1,
	}

	for index, item := range shortcuts {
		gui.buttons = append(gui.buttons, &program_button{shortcut: item})
		gui.matches[index] = true
	}

	if len(shortcuts) == 1 {
		gui.ready = 0
	}

	gui.editor.SingleLine = true
	gui.editor.Submit = true

	return gui
}

// load_ui_font loads Segoe UI, the font Tk uses for buttons and entries on
// Windows. Loading the single file avoids scanning the entire font directory.
func load_ui_font() ([]font.FontFace, font.Typeface) {
	windir := os.Getenv("WINDIR")
	if windir == "" {
		windir = `C:\Windows`
	}

	candidates := []string{
		filepath.Join(windir, "Fonts", "segoeui.ttf"),
	}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		candidates = append(candidates, filepath.Join(
			local, "Microsoft", "Windows", "Fonts", "segoeui.ttf",
		))
	}

	for _, candidate := range candidates {
		data, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}

		faces, err := opentype.ParseCollection(data)
		if err != nil || len(faces) == 0 {
			continue
		}

		return faces, faces[0].Font.Typeface
	}

	faces := gofont.Regular()
	return faces, faces[0].Font.Typeface
}

func (gui *launcher) run() {
	gui.window = new(app.Window)

	width, height := window_size(len(gui.buttons))
	gui.window.Option(
		app.Title("PGUI"),
		app.Decorated(true),
		app.Size(width, height),
	)
	gui.window.Perform(system.ActionCenter)

	var operations op.Ops
	size_applied := false
	for {
		event := gui.window.Event()
		switch event := event.(type) {
		case app.Win32ViewEvent:
			install_ime_subclass(event.HWND)

		case app.FrameEvent:
			if !size_applied {
				// Gio passes these sizes to Windows as client-area sizes, but
				// the initial MinSize/MaxSize clamp is applied before the
				// window frame dimensions are known. Applying them again after
				// the first frame produces the intended client size.
				size_applied = true
				gui.window.Option(
					app.Size(width, height),
					app.MinSize(width, height),
					app.MaxSize(width, height),
				)
				gui.window.Perform(system.ActionCenter)
			}

			graphics := app.NewContext(&operations, event)
			gui.frame(graphics)
			event.Frame(graphics.Ops)

		case app.DestroyEvent:
			if event.Err != nil {
				log.Printf("PGUI window closed with error: %v", event.Err)
			}
			return
		}
	}
}

func (gui *launcher) frame(graphics layout.Context) {
	gui.handle_close_keys(graphics)

	paint.FillShape(
		graphics.Ops,
		color_background,
		clip.Rect{Max: graphics.Constraints.Max}.Op(),
	)

	gtx := graphics
	gtx.Constraints.Min = gtx.Constraints.Max

	layout.Flex{Axis: layout.Vertical}.Layout(
		gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{
				Top:   unit.Dp(top_margin_dp),
				Left:  unit.Dp(top_side_margin_dp),
				Right: unit.Dp(top_side_margin_dp),
			}.Layout(gtx, gui.layout_top_bar)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Spacer{Height: unit.Dp(top_gap_dp)}.Layout(gtx)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{
				Top:    unit.Dp(grid_margin_dp),
				Bottom: unit.Dp(grid_margin_dp),
				Left:   unit.Dp(grid_margin_dp),
				Right:  unit.Dp(grid_margin_dp),
			}.Layout(gtx, gui.layout_grid)
		}),
	)
}

func (gui *launcher) handle_close_keys(gtx layout.Context) {
	if key_pressed(gtx, key.Filter{Name: key.NameEscape}) {
		gui.window.Perform(system.ActionClose)
		return
	}

	if key_pressed(gtx, key.Filter{Name: key.Name("W"), Required: key.ModCtrl}) {
		gui.window.Perform(system.ActionClose)
	}
}

func key_pressed(gtx layout.Context, filter key.Filter) bool {
	for {
		event, ok := gtx.Event(filter)
		if !ok {
			return false
		}

		keystroke, ok := event.(key.Event)
		if ok && keystroke.State == key.Press {
			return true
		}
	}
}

func (gui *launcher) layout_top_bar(gtx layout.Context) layout.Dimensions {
	height := gtx.Dp(unit.Dp(top_bar_height_dp))
	gtx.Constraints = layout.Exact(image.Pt(gtx.Constraints.Max.X, height))

	return layout.Flex{
		Axis:      layout.Horizontal,
		Alignment: layout.Middle,
		Gap:       gtx.Dp(unit.Dp(folder_gap_dp)),
	}.Layout(
		gtx,
		layout.Flexed(1, gui.layout_filter_entry),
		layout.Rigid(gui.layout_folder_button),
	)
}

func (gui *launcher) layout_filter_entry(gtx layout.Context) layout.Dimensions {
	size := gtx.Constraints.Max
	paint.FillShape(gtx.Ops, color_entry_background, clip.Rect{Max: size}.Op())

	submit := false
	// Drain editor events before Layout, because Layout consumes and
	// discards the SubmitEvent generated by the Return key.
	for {
		event, ok := gui.editor.Update(gtx)
		if !ok {
			break
		}

		if _, ok := event.(widget.SubmitEvent); ok {
			submit = true
		}
	}

	padding := layout.Inset{
		Top:    unit.Dp(5),
		Bottom: unit.Dp(5),
		Left:   unit.Dp(4),
		Right:  unit.Dp(4),
	}
	padding.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		gtx.Constraints.Min = gtx.Constraints.Max
		return gui.editor.Layout(
			gtx,
			gui.shaper,
			font.Font{Typeface: gui.face},
			unit.Sp(entry_text_size),
			text_material(gtx.Ops, color_text),
			text_material(gtx.Ops, color_selection),
		)
	})

	if !gui.focus_requested {
		gtx.Execute(key.FocusCmd{Tag: &gui.editor})
		gui.focus_requested = true
	}

	if submit {
		gui.apply_filter()
		gui.launch_ready()
	}

	return layout.Dimensions{Size: size}
}

func (gui *launcher) layout_folder_button(gtx layout.Context) layout.Dimensions {
	side := gtx.Dp(unit.Dp(folder_side_dp))
	size := image.Pt(side, side)
	gtx.Constraints = layout.Exact(size)

	if _, clicked := gui.open_button.Update(gtx); clicked {
		gui.open_folder()
	}

	return gui.open_button.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		background := color_background
		border := color_border

		if gui.open_button.Pressed() {
			background = color_pressed
			border = color_border_hover
		} else if gui.open_button.Hovered() {
			background = color_hover
			border = color_border_hover
		}

		paint_button_box(gtx, size, background, border)
		draw_folder_icon(gtx, size)

		return layout.Dimensions{Size: size}
	})
}

func (gui *launcher) layout_grid(gtx layout.Context) layout.Dimensions {
	gui.apply_filter()

	if len(gui.buttons) == 0 {
		return gui.layout_empty_grid(gtx)
	}

	columns, rows := grid_size(len(gui.buttons))
	gap := gtx.Dp(unit.Dp(cell_gap_dp))
	children := make([]layout.FlexChild, 0, rows)

	for row := 0; row < rows; row++ {
		row_index := row
		children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return gui.layout_row(gtx, row_index, columns)
		}))
	}

	return layout.Flex{
		Axis: layout.Vertical,
		Gap:  gap,
	}.Layout(gtx, children...)
}

func (gui *launcher) layout_row(gtx layout.Context, row int, columns int) layout.Dimensions {
	cell_width := gtx.Dp(unit.Dp(cell_width_dp))
	cell_height := gtx.Dp(unit.Dp(cell_height_dp))
	gap := gtx.Dp(unit.Dp(cell_gap_dp))

	children := make([]layout.FlexChild, columns)
	for column := 0; column < columns; column++ {
		index := row*columns + column
		if index >= len(gui.buttons) {
			children[column] = layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Dimensions{Size: image.Pt(cell_width, cell_height)}
			})
			continue
		}

		current := index
		children[column] = layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return gui.buttons[current].layout(
				gtx,
				gui,
				gui.matches[current],
				current == gui.ready,
			)
		})
	}

	return layout.Flex{
		Axis: layout.Horizontal,
		Gap:  gap,
	}.Layout(gtx, children...)
}

func (gui *launcher) layout_empty_grid(gtx layout.Context) layout.Dimensions {
	height := gtx.Dp(unit.Dp(cell_height_dp))
	width := gtx.Constraints.Max.X

	gtx.Constraints = layout.Exact(image.Pt(width, height))
	layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return widget.Label{
			MaxLines:  2,
			Alignment: text.Middle,
		}.Layout(
			gtx,
			gui.shaper,
			font.Font{Typeface: gui.face},
			unit.Sp(button_text_size),
			fmt.Sprintf("No shortcuts in %s", gui.folder),
			text_material(gtx.Ops, color_text_disabled),
		)
	})

	return layout.Dimensions{Size: image.Pt(width, height)}
}

func (gui *launcher) apply_filter() {
	query := strings.ToLower(gui.editor.Text())
	if query == gui.filter_text {
		return
	}

	gui.filter_text = query
	count := 0
	ready := -1

	for index := range gui.buttons {
		matches := query == "" || strings.Contains(gui.buttons[index].shortcut.search_name, query)
		gui.matches[index] = matches

		if matches {
			count++
			ready = index
		}
	}

	if count == 1 {
		gui.ready = ready
	} else {
		gui.ready = -1
	}
}

func (gui *launcher) launch_ready() {
	if gui.ready >= 0 {
		gui.launch(gui.buttons[gui.ready].shortcut)
	}
}

func (gui *launcher) launch(item shortcut) {
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		show_error(err)
		return
	}

	path, err := windows.UTF16PtrFromString(item.path)
	if err != nil {
		show_error(err)
		return
	}

	folder, err := windows.UTF16PtrFromString(filepath.Dir(item.path))
	if err != nil {
		show_error(err)
		return
	}

	err = windows.ShellExecute(0, verb, path, nil, folder, windows.SW_SHOWNORMAL)
	if err != nil {
		show_error(fmt.Errorf("could not open %s: %w", item.name, err))
		return
	}

	gui.window.Perform(system.ActionClose)
}

func (gui *launcher) open_folder() {
	command := exec.Command("explorer.exe", gui.folder)
	if err := command.Start(); err != nil {
		show_error(err)
	}
}

func (button *program_button) layout(
	gtx layout.Context,
	gui *launcher,
	enabled bool,
	highlighted bool,
) layout.Dimensions {
	size := image.Pt(
		gtx.Dp(unit.Dp(cell_width_dp)),
		gtx.Dp(unit.Dp(cell_height_dp)),
	)
	gtx.Constraints = layout.Exact(size)

	if !enabled {
		paint_button_box(gtx, size, color_background, color_border_disabled)
		gui.layout_button_label(gtx, size, button.shortcut.name, color_text_disabled)
		return layout.Dimensions{Size: size}
	}

	if _, clicked := button.clickable.Update(gtx); clicked {
		gui.launch(button.shortcut)
	}

	return button.clickable.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		background := color_background
		border := color_border

		if highlighted {
			background = color_highlight
			border = color_highlight
		} else if button.clickable.Pressed() {
			background = color_pressed
			border = color_border_hover
		} else if button.clickable.Hovered() {
			background = color_hover
			border = color_border_hover
		}

		paint_button_box(gtx, size, background, border)
		gui.layout_button_label(gtx, size, button.shortcut.name, color_text)

		return layout.Dimensions{Size: size}
	})
}

func (gui *launcher) layout_button_label(
	gtx layout.Context,
	size image.Point,
	label string,
	value color.NRGBA,
) {
	text_paint := text_material(gtx.Ops, value)
	gtx.Constraints = layout.Exact(size)
	layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		if gtx.Constraints.Max.X > 8 {
			gtx.Constraints.Max.X -= 8
		}

		return widget.Label{
			MaxLines:  1,
			Alignment: text.Middle,
		}.Layout(
			gtx,
			gui.shaper,
			font.Font{Typeface: gui.face},
			unit.Sp(button_text_size),
			label,
			text_paint,
		)
	})
}

func text_material(operations *op.Ops, value color.NRGBA) op.CallOp {
	recorder := op.Record(operations)
	paint.ColorOp{Color: value}.Add(operations)
	return recorder.Stop()
}

func paint_button_box(gtx layout.Context, size image.Point, background color.NRGBA, border color.NRGBA) {
	paint.FillShape(gtx.Ops, border, clip.Rect{Max: size}.Op())
	inner := image.Rect(1, 1, size.X-1, size.Y-1)
	paint.FillShape(gtx.Ops, background, clip.Rect{Min: inner.Min, Max: inner.Max}.Op())
}

func draw_folder_icon(gtx layout.Context, size image.Point) {
	left := size.X * 24 / 100
	right := size.X * 76 / 100
	top := size.Y * 32 / 100
	bottom := size.Y * 70 / 100
	tab_right := size.X * 48 / 100
	tab_bottom := size.Y * 40 / 100

	paint.FillShape(
		gtx.Ops,
		color_text,
		clip.Rect{
			Min: image.Pt(left, top),
			Max: image.Pt(tab_right, tab_bottom),
		}.Op(),
	)
	paint.FillShape(
		gtx.Ops,
		color_text,
		clip.Rect{
			Min: image.Pt(left, tab_bottom-1),
			Max: image.Pt(right, bottom),
		}.Op(),
	)
}

func show_error(err error) {
	log.Printf("PGUI: %v", err)

	text, text_error := windows.UTF16PtrFromString(err.Error())
	if text_error != nil {
		return
	}

	caption, _ := windows.UTF16PtrFromString("PGUI")
	windows.MessageBox(0, text, caption, windows.MB_OK|windows.MB_ICONERROR)
}

func find_shortcut_folder() string {
	directory := "."
	if executable, err := os.Executable(); err == nil {
		directory = filepath.Dir(executable)
	}

	candidate := filepath.Join(directory, "PGUI")
	if info, err := os.Stat(candidate); err == nil && info.IsDir() {
		return candidate
	}

	home := os.Getenv("USERPROFILE")
	if home == "" {
		home, _ = os.UserHomeDir()
	}

	return filepath.Join(home, "PGUI")
}

func find_shortcuts(folder string) ([]shortcut, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	shortcuts := make([]shortcut, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		filename := entry.Name()
		if !strings.EqualFold(filepath.Ext(filename), ".lnk") {
			continue
		}

		name := strings.TrimSuffix(filename, filepath.Ext(filename))
		shortcuts = append(shortcuts, shortcut{
			path:        filepath.Join(folder, filename),
			name:        name,
			search_name: strings.ToLower(name),
		})
	}

	sort.Slice(shortcuts, func(a int, b int) bool {
		left := strings.ToLower(shortcuts[a].name)
		right := strings.ToLower(shortcuts[b].name)
		if left == right {
			return shortcuts[a].name < shortcuts[b].name
		}
		return left < right
	})

	return shortcuts, nil
}

func grid_size(count int) (columns int, rows int) {
	if count < 1 {
		return 1, 1
	}

	columns = int(math.Sqrt(float64(count)))
	if columns < 1 {
		columns = 1
	}

	rows = (count + columns - 1) / columns
	return columns, rows
}

func window_size(count int) (unit.Dp, unit.Dp) {
	columns, rows := grid_size(count)

	width := (2 * grid_margin_dp) +
		(columns * cell_width_dp) +
		((columns - 1) * cell_gap_dp)
	if width < min_width_dp {
		width = min_width_dp
	}

	height := top_margin_dp +
		top_bar_height_dp +
		top_gap_dp +
		(2 * grid_margin_dp) +
		(rows * cell_height_dp) +
		((rows - 1) * cell_gap_dp)

	return unit.Dp(width), unit.Dp(height)
}
