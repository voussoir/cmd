# This modifies git-gui.tcl
# Place it near the other binds, such as `bind $ui_diff <Button-1>   {focus %W}`

bind $ui_diff <Key-s> {
    set bbox [$ui_diff bbox insert]
    if {$bbox ne {}} {
        lassign $bbox x y
        apply_or_revert_range_or_line $x $y 0
        do_rescan
    }
    break
}
