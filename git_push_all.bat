@echo off
git remote | eval !i "f'git push {x} %*'" | do_cmd
git remote | eval !i "f'git push {x} --tags %*'" | do_cmd
