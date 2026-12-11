import time
import sys

def main(argv):
    print(time.strftime(sys.argv[1]))
    return 0

if __name__ == '__main__':
    raise SystemExit(main(sys.argv[1:]))

