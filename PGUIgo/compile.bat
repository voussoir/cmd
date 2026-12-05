set CGO_ENABLED=0

svgrender pgui.svg 256 128 64 48 32 16
icoconvert pgui_*.png --output pgui.ico
go run github.com/tc-hib/go-winres@v0.3.3 simply --icon pgui.ico --manifest none --arch amd64 --product-name PGUI --file-description "PGUI program launcher"
go build -buildvcs=false -trimpath -ldflags="-s -w -H=windowsgui" -o PGUI.exe .

rem Under deepseek's working directory, this may be needed to restore the
rem folder's trust level:
rem icacls "." /setintegritylevel "(OI)(CI)M" /T /C
recycle pgui_*.png pgui.ico *.syso
