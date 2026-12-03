cd /media/username/home/Deve/zen-cap/cmd/autobox && ./box.sh build 2>&1 | tail -3 && ./box.sh up 2>&1 | tail -8

Will hang, need to ensure that it won't hang regardless as it's time consuming to terminate agent mistakes causing it to hang

The autobox environment should works like async, no hard blocking the cause the command of agent to be locked in