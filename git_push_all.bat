@echo off
git remote | eval !i "f'git push {x} %*'" | do_cmd
