import socket, struct

A_CNXN = 0x4e584e43
A_AUTH = 0x48545541
A_OPEN = 0x4e45504f
A_OKAY = 0x59414b4f
A_WRTE = 0x45545257
A_CLSE = 0x45534c43

def pkt(cmd, a0, a1, data=b''):
    chk = 0
    for b in data:
        chk = (chk + b) & 0xffffffff
    return struct.pack('<IIIIII', cmd, a0, a1, len(data), chk, cmd ^ 0xffffffff) + data

def recv_pkt(s):
    hdr = b''
    while len(hdr) < 24:
        c = s.recv(24 - len(hdr))
        if not c:
            return None
        hdr += c
    cmd, a0, a1, dlen, dchk, magic = struct.unpack('<IIIIII', hdr)
    data = b''
    while len(data) < dlen:
        c = s.recv(dlen - len(data))
        if not c:
            break
        data += c
    return (cmd, a0, a1, data)

for host in ('127.0.0.1', '192.168.3.172'):
    print('=== target', host, '===')
    try:
        s = socket.create_connection((host, 5555), 3)
        s.settimeout(4)
        s.sendall(pkt(A_CNXN, 0x01000000, 262144, b'host::dsh-probe\x00'))
        r = recv_pkt(s)
        if r is None:
            print('NO_REPLY')
        else:
            cmd = r[0]
            name = {A_CNXN:'CNXN', A_AUTH:'AUTH', A_OPEN:'OPEN', A_OKAY:'OKAY', A_WRTE:'WRTE', A_CLSE:'CLSE'}.get(cmd, hex(cmd))
            print('REPLY_CMD=', name, 'arg0=', hex(r[1]), 'arg1=', r[2], 'data=', r[3][:160])
        s.close()
    except Exception as e:
        print('ERR', type(e).__name__, str(e))
