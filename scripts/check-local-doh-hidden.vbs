' Chay check-local-doh.ps1 khong hien cua so PowerShell (watchdog 5 phut/lan).
Set sh = CreateObject("WScript.Shell")
sh.Run "powershell -ExecutionPolicy Bypass -WindowStyle Hidden -NoProfile -File ""D:\gcmo-project\public_b1s_locket\scripts\check-local-doh.ps1""", 0, False
