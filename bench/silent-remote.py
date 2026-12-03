# A git remote that accepts the connection and then says nothing, like GitHub during a network blip.
# Usage: python3 bench/silent-remote.py <port>   (runs until killed)
import socket, sys, threading, time
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen(64)
held = []
while True:
    c, _ = s.accept(); held.append(c)  # keep it open, never answer
